// Package sessionbuf holds one session's Bash captures on local disk
// until the session ends and the keep rules have run (TBU-302).
//
// Layout: <root>/<session-id>/ is an outbox directory, so every append
// gets the outbox's write-fsync-rename durability and concurrent hook
// processes never share a file. Nothing here is ever sent to the
// store: the caller distils a session, queues the survivors to the
// main outbox, then releases its Claim.
package sessionbuf

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/ogham-mcp/ogham-cli/internal/native/outbox"
)

// Buffer is the root directory of all session buffers.
type Buffer struct {
	Root string
	now  func() time.Time
}

// ErrBadSessionID rejects IDs that could escape Root.
var ErrBadSessionID = errors.New("sessionbuf: invalid session id")

var validID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,127}$`)

// DefaultRoot honours OGHAM_SESSIONS_DIR, else <UserCacheDir>/ogham/sessions.
// It is a sibling of the outbox, not inside it, so the main drainer
// can never pick up a raw capture.
func DefaultRoot() (string, error) {
	if override := os.Getenv("OGHAM_SESSIONS_DIR"); override != "" {
		return override, nil
	}
	cache, err := os.UserCacheDir()
	if err != nil {
		return "", fmt.Errorf("sessionbuf: user cache dir: %w", err)
	}
	return filepath.Join(cache, "ogham", "sessions"), nil
}

// New opens the buffer root, creating it (0700) if absent.
func New(root string) (*Buffer, error) {
	if root == "" {
		return nil, errors.New("sessionbuf: root is required")
	}
	if err := os.MkdirAll(root, 0o700); err != nil {
		return nil, fmt.Errorf("sessionbuf: mkdir %s: %w", root, err)
	}
	return &Buffer{Root: root, now: time.Now}, nil
}

func (b *Buffer) dir(sessionID string) (string, error) {
	if !validID.MatchString(sessionID) {
		return "", ErrBadSessionID
	}
	return filepath.Join(b.Root, sessionID), nil
}

// Append durably adds one record to the session's buffer.
func (b *Buffer) Append(sessionID string, rec *outbox.Record) error {
	d, err := b.dir(sessionID)
	if err != nil {
		return err
	}
	box, err := outbox.New(d)
	if err != nil {
		return err
	}
	return box.Write(rec)
}

// Load returns the session's records, oldest first. A session with no
// buffer yields an empty slice, not an error.
func (b *Buffer) Load(sessionID string) ([]*outbox.Record, error) {
	d, err := b.dir(sessionID)
	if err != nil {
		return nil, err
	}
	if _, statErr := os.Stat(d); os.IsNotExist(statErr) {
		return nil, nil
	}
	return (&outbox.Outbox{Dir: d}).ReadAll()
}

// Remove deletes the session's buffer. Missing is not an error.
func (b *Buffer) Remove(sessionID string) error {
	d, err := b.dir(sessionID)
	if err != nil {
		return err
	}
	return os.RemoveAll(d)
}

// claimPrefix marks a buffer taken for distillation. The leading dot
// keeps it out of validID, so Idle and Append never see it.
const claimPrefix = ".claim."

// Claim is a session buffer one process has taken exclusively.
type Claim struct {
	SessionID string
	dir       string
}

// Claim atomically takes the session's buffer for distillation by
// renaming it aside. Exactly one of any number of racing callers
// (SessionEnd, sweeps in other terminals) wins; the rest get nil, nil.
// Appends that arrive after the claim start a fresh buffer under the
// same id instead of being deleted undistilled.
func (b *Buffer) Claim(sessionID string) (*Claim, error) {
	src, err := b.dir(sessionID)
	if err != nil {
		return nil, err
	}
	dst := filepath.Join(b.Root, claimPrefix+sessionID+"."+randHex())
	if rerr := os.Rename(src, dst); rerr != nil {
		if os.IsNotExist(rerr) {
			return nil, nil
		}
		return nil, fmt.Errorf("sessionbuf: claim: %w", rerr)
	}
	stampClaim(dst, b.now())
	return &Claim{SessionID: sessionID, dir: dst}, nil
}

// stampClaim sets the claimed directory's mtime to the claim time.
// A rename leaves mtime untouched, so without this a just-claimed
// buffer would already look stale to StaleClaims. Files inside keep
// their times; newestMod takes the newest, so the stamp wins.
func stampClaim(dir string, at time.Time) { _ = os.Chtimes(dir, at, at) }

// Load returns the claimed records, oldest first.
func (c *Claim) Load() ([]*outbox.Record, error) {
	return (&outbox.Outbox{Dir: c.dir}).ReadAll()
}

// Release deletes the claimed buffer.
func (c *Claim) Release() error { return os.RemoveAll(c.dir) }

// StaleClaims re-claims buffers whose distiller died mid-way (claimed
// more than olderThan ago), so a crash does not strand them. The
// re-claim is a rename too, so two recoverers cannot both win.
func (b *Buffer) StaleClaims(olderThan time.Duration) ([]*Claim, error) {
	entries, err := os.ReadDir(b.Root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("sessionbuf: read root: %w", err)
	}
	cutoff := b.now().Add(-olderThan)
	var out []*Claim
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || !strings.HasPrefix(name, claimPrefix) {
			continue
		}
		rest := strings.TrimPrefix(name, claimPrefix)
		dot := strings.LastIndex(rest, ".")
		if dot <= 0 || !validID.MatchString(rest[:dot]) {
			continue
		}
		latest, lerr := newestMod(filepath.Join(b.Root, name))
		if lerr != nil || !latest.Before(cutoff) {
			continue
		}
		id := rest[:dot]
		dst := filepath.Join(b.Root, claimPrefix+id+"."+randHex())
		if os.Rename(filepath.Join(b.Root, name), dst) == nil {
			stampClaim(dst, b.now())
			out = append(out, &Claim{SessionID: id, dir: dst})
		}
	}
	return out, nil
}

func randHex() string {
	var buf [4]byte
	_, _ = rand.Read(buf[:])
	return hex.EncodeToString(buf[:])
}

// Idle lists sessions whose buffer has not been written for longer
// than olderThan. These are sessions whose SessionEnd never fired
// (crash, kill, a client without the event).
func (b *Buffer) Idle(olderThan time.Duration) ([]string, error) {
	entries, err := os.ReadDir(b.Root)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("sessionbuf: read root: %w", err)
	}
	cutoff := b.now().Add(-olderThan)
	var out []string
	for _, e := range entries {
		if !e.IsDir() || !validID.MatchString(e.Name()) {
			continue
		}
		latest, lerr := newestMod(filepath.Join(b.Root, e.Name()))
		if lerr != nil {
			continue
		}
		if latest.Before(cutoff) {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

func newestMod(dir string) (time.Time, error) {
	info, err := os.Stat(dir)
	if err != nil {
		return time.Time{}, err
	}
	latest := info.ModTime()
	entries, err := os.ReadDir(dir)
	if err != nil {
		return latest, err
	}
	for _, e := range entries {
		if fi, ierr := e.Info(); ierr == nil && fi.ModTime().After(latest) {
			latest = fi.ModTime()
		}
	}
	return latest, nil
}
