// Package distill decides which of a session's Bash events are worth
// keeping as memories (TBU-302). It is pure policy: no files, no
// store, no clock. The hook adapters in cmd/ feed it events read from
// the session buffer and queue whatever it returns.
//
// Two keep rules, chosen on 2026-12-03 and sized by a dry run
// (2026-12-05..08: 1,424 records, 4 promotions):
//
//   - error then fix: a command failed for a known reason and a
//     command with the same match key then succeeded within Window.
//   - repeated failure: the same match key failed at least twice for a
//     known reason and nothing fixed it.
//
// Everything else is dropped. Returning nothing is the normal outcome,
// and the reason this exists rather than storing every command: the
// deprecated inscribe hook could not decline, and diluted recall.
package distill

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"
)

// Window bounds how long after a failure a success still counts as
// its fix.
const Window = 30 * time.Minute

// maxCommandLen bounds each command quoted in a promotion.
const maxCommandLen = 200

// Rule names, also used as tag values by the caller.
const (
	RuleErrorThenFix    = "error-then-fix"
	RuleRepeatedFailure = "repeated-failure"
)

// Event is one captured Bash call.
type Event struct {
	At time.Time
	// Command is the secret-masked command, for display only.
	Command string
	// Key is MatchKey of the UNMASKED command. Masking rewrites path
	// segments and IDs (29% of dry-run records), so comparing masked
	// commands misses real retries.
	Key         string
	Failed      bool
	Interrupted bool
	// ErrClass is filters.ErrorClass of the failure, "" on success.
	ErrClass string
}

// Promotion is one memory the session earned.
type Promotion struct {
	Rule    string
	At      time.Time
	Content string
	// ErrClass is the reason the command failed.
	ErrClass string
}

// explained mirrors filters.IsExplained without importing filters, so
// this package stays dependency-free.
func explained(class string) bool {
	return class != "" && !strings.HasPrefix(class, "exit ")
}

// Distill applies the keep rules to one session's events, in any order.
func Distill(events []Event) []Promotion {
	evs := append([]Event(nil), events...)
	sort.SliceStable(evs, func(i, j int) bool { return evs[i].At.Before(evs[j].At) })

	type run struct {
		first, last Event
		count       int
	}
	open := map[string]*run{}
	var out []Promotion

	closeRun := func(r *run) {
		if r.count >= 2 {
			out = append(out, Promotion{
				Rule:     RuleRepeatedFailure,
				At:       r.last.At,
				ErrClass: r.last.ErrClass,
				Content: fmt.Sprintf("Bash lesson (%s): `%s` failed %d times in one session and was not fixed.",
					r.last.ErrClass, clip(r.first.Command), r.count),
			})
		}
	}

	for _, e := range evs {
		if e.Key == "" || e.Interrupted {
			continue
		}
		r, ok := open[e.Key]
		if ok && e.At.Sub(r.last.At) > Window {
			closeRun(r)
			delete(open, e.Key)
			r, ok = nil, false
		}
		if e.Failed {
			if !explained(e.ErrClass) {
				continue
			}
			if !ok {
				open[e.Key] = &run{first: e, last: e, count: 1}
			} else {
				r.last = e
				r.count++
			}
			continue
		}
		if ok {
			times := ""
			if r.count > 1 {
				times = fmt.Sprintf(" %d times", r.count)
			}
			out = append(out, Promotion{
				Rule:     RuleErrorThenFix,
				At:       e.At,
				ErrClass: r.last.ErrClass,
				Content: fmt.Sprintf("Bash lesson (%s): `%s` failed%s; `%s` worked.",
					r.last.ErrClass, clip(r.first.Command), times, clip(e.Command)),
			})
			delete(open, e.Key)
		}
	}

	// Close what is left in a stable order.
	keys := make([]string, 0, len(open))
	for k := range open {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return open[keys[i]].first.At.Before(open[keys[j]].first.At) })
	for _, k := range keys {
		closeRun(open[k])
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].At.Before(out[j].At) })
	return out
}

const cdArg = `(?:"[^"]*"|'[^']*'|\S+)`

var (
	// A leading `cd X`, `export ...` or `VAR=val` segment joined by
	// && or ; -- the shape behind 10 of 13 false pairs in the dry run.
	leadingNoise = regexp.MustCompile(`^\s*(?:(?:cd\s+` + cdArg + `|export\s+[^;&]+|[A-Za-z_][A-Za-z0-9_]*=\S*)\s*(?:&&|;)\s*)+`)
	cdTarget     = regexp.MustCompile(`cd\s+(` + cdArg + `)\s*(?:&&|;)`)
	envAssign    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)
	// Options whose next token is a credential. The key is a hash, but
	// an unsalted hash of a short password is guessable offline, so the
	// value is dropped rather than hashed.
	secretFlag = regexp.MustCompile(`^(?:-p|-P|--pass(?:word)?|--token|--secret|--api-key)$`)
)

// matchTokens is how many leading tokens identify "the same command".
const matchTokens = 3

// MatchKey returns an opaque key identifying a command for retry
// matching. Call it on the raw command BEFORE masking; the key is a
// hash, so no command text is carried in it.
//
// The directory the command runs in is part of the key: `make test`
// failing in one repo and passing in another is not a fix. It is the
// last leading `cd` target when there is one, else cwd.
func MatchKey(cmd, cwd string) string {
	dir := cwd
	if lead := leadingNoise.FindString(cmd); lead != "" {
		if all := cdTarget.FindAllStringSubmatch(lead, -1); len(all) > 0 {
			t := strings.Trim(all[len(all)-1][1], `"'`)
			if filepath.IsAbs(t) || strings.HasPrefix(t, "~") || cwd == "" {
				dir = t
			} else {
				dir = filepath.Join(cwd, t)
			}
		}
		cmd = cmd[len(lead):]
	}
	var toks []string
	skipNext := false
	for _, t := range strings.Fields(cmd) {
		if len(toks) == 0 && envAssign.MatchString(t) {
			continue
		}
		if skipNext {
			t, skipNext = "?", false
		} else if secretFlag.MatchString(t) {
			skipNext = true
		}
		toks = append(toks, t)
		if len(toks) == matchTokens {
			break
		}
	}
	if len(toks) == 0 {
		return ""
	}
	sum := sha256.Sum256([]byte(filepath.Clean(dir) + "\x00" + strings.Join(toks, " ")))
	return hex.EncodeToString(sum[:8])
}

func clip(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) <= maxCommandLen {
		return s
	}
	return string(r[:maxCommandLen]) + "..."
}
