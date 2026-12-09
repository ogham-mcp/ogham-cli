package cmd

// TBU-302: session buffer for Bash captures.
//
// `hooks run buffer` (PostToolUse + PostToolUseFailure, matcher Bash)
// appends each call to a per-session buffer on local disk.
// `hooks run session-end` (SessionEnd) runs the keep rules over that
// session, queues the survivors to the main outbox, and deletes the
// buffer. Sessions whose SessionEnd never fired are swept at the next
// session-start or drain once idle for sessionIdleAfter.
//
// Raw Bash never reaches the store. That is what keeps #26 step 3
// (Bash out of defaultPostToolMatcher, on measurement) true: post-tool
// still never sees Bash; only distilled lessons are stored, and the
// 2026-12-05..08 dry run sized them at 4 per 1,424 captures.

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/ogham-mcp/ogham-cli/internal/native/distill"
	"github.com/ogham-mcp/ogham-cli/internal/native/filters"
	"github.com/ogham-mcp/ogham-cli/internal/native/outbox"
	"github.com/ogham-mcp/ogham-cli/internal/native/sessionbuf"
)

// sessionIdleAfter is how long an unended session buffer waits before
// the sweep distils it. Long enough that a live session paused over
// lunch is not cut in half.
const sessionIdleAfter = 24 * time.Hour

const (
	bufferSource  = "hook:session-buffer"
	distillSource = "hook:session-distill"
)

// runBuffer captures one Bash call into the session buffer. It never
// touches the network or the store, so it needs no backend config.
func runBuffer(input map[string]any, profile string) error {
	if getField(input, "tool_name", "") != "Bash" {
		return nil
	}
	sessionID := getField(input, "session_id", "")
	if sessionID == "" {
		return nil // nothing to group by; drop rather than guess
	}
	toolInput, _ := input["tool_input"].(map[string]any)
	cmd := getField(toolInput, "command", "")
	if cmd == "" {
		return nil
	}

	outcome := readToolOutcome(input)
	oc := &outbox.Outcome{
		Failed:      outcome.Known && outcome.Failed,
		Interrupted: outcome.Interrupted,
		// Key from the RAW command, before masking rewrites it.
		MatchKey: distill.MatchKey(cmd, getField(input, "cwd", "")),
	}
	if oc.Failed {
		// The error text is read here, labelled, and dropped.
		errText, _ := input["error"].(string)
		oc.ErrorClass = filters.ErrorClass(errText)
	}

	root, err := sessionbuf.DefaultRoot()
	if err != nil {
		return fmt.Errorf("buffer: %w", err)
	}
	buf, err := sessionbuf.New(root)
	if err != nil {
		return fmt.Errorf("buffer: %w", err)
	}
	err = buf.Append(sessionID, &outbox.Record{
		Content:   filters.MaskSecrets(cmd),
		Profile:   profile,
		Source:    bufferSource,
		Tags:      []string{"tool:Bash", "session:" + sessionID},
		SessionID: sessionID,
		ToolName:  "Bash",
		Cwd:       getField(input, "cwd", ""),
		Outcome:   oc,
	})
	if errors.Is(err, sessionbuf.ErrBadSessionID) {
		return nil // a capture hook drops what it cannot file
	}
	return err
}

// runSessionEnd distils the ending session.
func runSessionEnd(input map[string]any, profile string, w io.Writer) error {
	sessionID := getField(input, "session_id", "")
	if sessionID == "" {
		return nil
	}
	buf, box, err := openSessionStores()
	if err != nil {
		return err
	}
	claim, err := buf.Claim(sessionID)
	if errors.Is(err, sessionbuf.ErrBadSessionID) {
		return nil
	}
	if err != nil {
		return err
	}
	n := 0
	if claim != nil { // nil: nothing buffered, or a sweep got there first
		if n, err = distillClaim(box, claim, profile); err != nil {
			return err
		}
	}
	// Sweep here too, not only at session-start: buffering works
	// without a backend, so installs that never reach the native
	// session-start path must still clean up.
	sweepIdleSessions(profile, w)
	if n > 0 {
		fmt.Fprintf(w, "ogham: session distilled -- %d lesson%s queued\n", n, plural(n, "", "s"))
	}
	return nil
}

// sweepIdleSessions distils every buffer idle for sessionIdleAfter.
// Best-effort: failures are reported, never returned, so session-start
// still produces its context.
func sweepIdleSessions(profile string, w io.Writer) {
	buf, box, err := openSessionStores()
	if err != nil {
		fmt.Fprintf(w, "ogham: session sweep warning: %v\n", err)
		return
	}
	ids, err := buf.Idle(sessionIdleAfter)
	if err != nil {
		fmt.Fprintf(w, "ogham: session sweep warning: %v\n", err)
		return
	}
	var claims []*sessionbuf.Claim
	for _, id := range ids {
		c, cerr := buf.Claim(id)
		if cerr != nil {
			fmt.Fprintf(w, "ogham: session sweep warning (%s): %v\n", id, cerr)
			continue
		}
		if c != nil { // nil: another process claimed it first
			claims = append(claims, c)
		}
	}
	stale, serr := buf.StaleClaims(sessionIdleAfter)
	if serr != nil {
		fmt.Fprintf(w, "ogham: session sweep warning: %v\n", serr)
	}
	for _, c := range append(claims, stale...) {
		if _, derr := distillClaim(box, c, profile); derr != nil {
			fmt.Fprintf(w, "ogham: session sweep warning (%s): %v\n", c.SessionID, derr)
		}
	}
}

func openSessionStores() (*sessionbuf.Buffer, *outbox.Outbox, error) {
	root, err := sessionbuf.DefaultRoot()
	if err != nil {
		return nil, nil, err
	}
	buf, err := sessionbuf.New(root)
	if err != nil {
		return nil, nil, err
	}
	dir, err := outbox.DefaultDir()
	if err != nil {
		return nil, nil, err
	}
	box, err := outbox.New(dir)
	if err != nil {
		return nil, nil, err
	}
	return buf, box, nil
}

// distillClaim runs the keep rules over one claimed session, queues
// the promotions, then releases the claim. The claim is what stops two
// processes distilling the same session. Promotions are written before
// the release: a crash in between leaves a stale claim that is
// re-distilled after sessionIdleAfter (a duplicate) rather than losing
// the lesson.
func distillClaim(box *outbox.Outbox, claim *sessionbuf.Claim, profile string) (int, error) {
	sessionID := claim.SessionID
	recs, err := claim.Load()
	if err != nil {
		return 0, err
	}
	events := make([]distill.Event, 0, len(recs))
	recProfile := profile
	for _, r := range recs {
		if r.Outcome == nil {
			continue
		}
		if r.Profile != "" {
			recProfile = r.Profile
		}
		events = append(events, distill.Event{
			At:          r.EnqueuedAt,
			Command:     r.Content,
			Key:         r.Outcome.MatchKey,
			Failed:      r.Outcome.Failed,
			Interrupted: r.Outcome.Interrupted,
			ErrClass:    r.Outcome.ErrorClass,
		})
	}

	promos := distill.Distill(events)
	for _, p := range promos {
		rec := &outbox.Record{
			Content: p.Content,
			Profile: recProfile,
			Source:  distillSource,
			Tags: []string{
				"type:gotcha",
				"tool:Bash",
				"rule:" + p.Rule,
				"error:" + strings.ReplaceAll(p.ErrClass, " ", "-"),
				"session:" + sessionID,
			},
			SessionID: sessionID,
			ToolName:  "Bash",
		}
		if werr := box.Write(rec); werr != nil {
			return 0, fmt.Errorf("session-end: queue lesson: %w", werr)
		}
	}
	if rerr := claim.Release(); rerr != nil {
		return len(promos), fmt.Errorf("session-end: remove buffer: %w", rerr)
	}
	return len(promos), nil
}
