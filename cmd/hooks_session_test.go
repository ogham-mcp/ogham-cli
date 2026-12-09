package cmd

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ogham-mcp/ogham-cli/internal/native/distill"
	"github.com/ogham-mcp/ogham-cli/internal/native/outbox"
	"github.com/ogham-mcp/ogham-cli/internal/native/sessionbuf"
)

func sessionEnv(t *testing.T) (sessions, box string) {
	t.Helper()
	sessions, box = t.TempDir(), t.TempDir()
	t.Setenv("OGHAM_SESSIONS_DIR", sessions)
	t.Setenv("OGHAM_OUTBOX_DIR", box)
	return sessions, box
}

func bashPayload(event, sessionID, cmd string, extra map[string]any) map[string]any {
	in := map[string]any{
		"hook_event_name": event,
		"session_id":      sessionID,
		"tool_name":       "Bash",
		"tool_input":      map[string]any{"command": cmd},
		"cwd":             "/repo",
	}
	for k, v := range extra {
		in[k] = v
	}
	return in
}

func readOutbox(t *testing.T, dir string) []*outbox.Record {
	t.Helper()
	recs, err := (&outbox.Outbox{Dir: dir}).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

const leakyToken = "ghp_0123456789abcdefghijklmnopqrstuvwxyz"

func TestSessionErrorThenFixEndToEnd(t *testing.T) {
	sessions, boxDir := sessionEnv(t)
	const sid = "sess-e2e"

	steps := []map[string]any{
		bashPayload("PostToolUseFailure", sid, "cd /repo && go test ./pkg", map[string]any{
			"error": "Exit code 1\n--- FAIL: TestX\nusing token " + leakyToken,
		}),
		bashPayload("PostToolUse", sid, "ls", map[string]any{"tool_response": map[string]any{"stdout": "x"}}),
		bashPayload("PostToolUse", sid, "go test ./pkg -run TestX", map[string]any{"tool_response": map[string]any{"stdout": "ok"}}),
	}
	for _, in := range steps {
		if err := runBuffer(in, "work"); err != nil {
			t.Fatal(err)
		}
		time.Sleep(2 * time.Millisecond) // distinct enqueue order
	}
	if recs := readOutbox(t, boxDir); len(recs) != 0 {
		t.Fatalf("buffer must not touch the main outbox; found %d", len(recs))
	}

	var w bytes.Buffer
	if err := runSessionEnd(map[string]any{"session_id": sid}, "work", &w); err != nil {
		t.Fatal(err)
	}
	recs := readOutbox(t, boxDir)
	if len(recs) != 1 {
		t.Fatalf("want 1 lesson queued, got %d", len(recs))
	}
	r := recs[0]
	if r.Source != distillSource || !strings.Contains(r.Content, "test failure") ||
		!strings.Contains(r.Content, "go test ./pkg -run TestX") {
		t.Errorf("unexpected lesson: %+v", r)
	}
	tags := strings.Join(r.Tags, ",")
	for _, want := range []string{"rule:error-then-fix", "error:test-failure", "session:" + sid} {
		if !strings.Contains(tags, want) {
			t.Errorf("tags %q missing %q", tags, want)
		}
	}
	if _, err := os.Stat(filepath.Join(sessions, sid)); !os.IsNotExist(err) {
		t.Errorf("buffer should be removed after session-end, stat err = %v", err)
	}
}

// #26 finding 1 for failures: stderr is labelled and dropped. Nothing
// written anywhere -- buffer or outbox -- may contain it.
func TestStderrNeverWritten(t *testing.T) {
	sessions, boxDir := sessionEnv(t)
	const sid = "sess-leak"
	in := bashPayload("PostToolUseFailure", sid, "gh auth status", map[string]any{
		"error": "Exit code 1\nPermission denied for " + leakyToken,
	})
	_ = runBuffer(in, "work")
	_ = runBuffer(in, "work")
	assertNoLeak(t, sessions)
	_ = runSessionEnd(map[string]any{"session_id": sid}, "work", &bytes.Buffer{})
	if len(readOutbox(t, boxDir)) != 1 {
		t.Fatal("repeated explained failure should queue one lesson")
	}
	assertNoLeak(t, boxDir)
}

func assertNoLeak(t *testing.T, root string) {
	t.Helper()
	_ = filepath.Walk(root, func(p string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return nil
		}
		data, _ := os.ReadFile(p)
		if bytes.Contains(data, []byte(leakyToken)) || bytes.Contains(data, []byte("Permission denied for")) {
			t.Errorf("%s contains stderr text", p)
		}
		return nil
	})
}

func TestSessionWithNoLessonQueuesNothing(t *testing.T) {
	sessions, boxDir := sessionEnv(t)
	const sid = "sess-quiet"
	for _, c := range []string{"ls", "git status", "go build ./..."} {
		_ = runBuffer(bashPayload("PostToolUse", sid, c, nil), "work")
	}
	_ = runSessionEnd(map[string]any{"session_id": sid}, "work", &bytes.Buffer{})
	if n := len(readOutbox(t, boxDir)); n != 0 {
		t.Fatalf("want nothing queued, got %d", n)
	}
	if _, err := os.Stat(filepath.Join(sessions, sid)); !os.IsNotExist(err) {
		t.Error("buffer should still be removed")
	}
}

func TestBufferIgnoresNonBashAndMissingSession(t *testing.T) {
	sessions, _ := sessionEnv(t)
	in := bashPayload("PostToolUse", "s1", "ls", nil)
	in["tool_name"] = "Edit"
	_ = runBuffer(in, "work")
	_ = runBuffer(bashPayload("PostToolUse", "", "ls", nil), "work")
	entries, _ := os.ReadDir(sessions)
	if len(entries) != 0 {
		t.Fatalf("nothing should be buffered, found %d entries", len(entries))
	}
}

func TestReadToolOutcomeFailureEvent(t *testing.T) {
	got := readToolOutcome(map[string]any{"hook_event_name": "PostToolUseFailure", "error": "Exit code 1"})
	if !got.Known || !got.Failed || got.Interrupted {
		t.Errorf("failure event: %+v", got)
	}
	got = readToolOutcome(map[string]any{"hook_event_name": "PostToolUseFailure", "is_interrupt": true})
	if got.Known || got.Failed || !got.Interrupted {
		t.Errorf("interrupt is not a failure: %+v", got)
	}
}

func TestSweepDistilsIdleSessions(t *testing.T) {
	sessions, boxDir := sessionEnv(t)
	const sid = "sess-crashed"
	in := bashPayload("PostToolUseFailure", sid, "make build", map[string]any{"error": "Exit code 2\nsyntax error"})
	_ = runBuffer(in, "work")
	_ = runBuffer(in, "work")

	past := time.Now().Add(-2 * sessionIdleAfter)
	dir := filepath.Join(sessions, sid)
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		_ = os.Chtimes(filepath.Join(dir, e.Name()), past, past)
	}
	_ = os.Chtimes(dir, past, past)
	// A live session must be left alone.
	_ = runBuffer(bashPayload("PostToolUse", "sess-live", "ls", nil), "work")

	sweepIdleSessions("work", &bytes.Buffer{})

	if n := len(readOutbox(t, boxDir)); n != 1 {
		t.Fatalf("want 1 lesson from the idle session, got %d", n)
	}
	b, _ := sessionbuf.New(sessions)
	if recs, _ := b.Load("sess-live"); len(recs) != 1 {
		t.Errorf("live session buffer should be untouched, has %d", len(recs))
	}
}

// Bash may reach only the buffer verb, which writes local disk; it
// must never be routed to post-tool, which stores (#26 step 3).
func TestBashRoutesOnlyToBuffer(t *testing.T) {
	const bin = "/usr/local/bin/ogham"
	for event, entry := range buildSessionBufferHookSet(bin) {
		inner := entry["hooks"].([]map[string]string)
		cmd := inner[0]["command"]
		if strings.Contains(cmd, "post-tool") {
			t.Errorf("%s routes to post-tool: %q", event, cmd)
		}
		if !strings.HasPrefix(cmd, bin+" ") {
			t.Errorf("%s: command %q lacks binary prefix", event, cmd)
		}
	}
	set := buildSessionBufferHookSet(bin)
	for _, ev := range []string{"PostToolUse", "PostToolUseFailure", "SessionEnd"} {
		if _, ok := set[ev]; !ok {
			t.Errorf("session buffer set missing %s", ev)
		}
	}
	if m, _ := set["PostToolUseFailure"]["matcher"].(string); m != "Bash" {
		t.Errorf("PostToolUseFailure matcher = %q; want Bash", m)
	}
	if !oghamGoHookCommandRegex.MatchString(set["SessionEnd"]["hooks"].([]map[string]string)[0]["command"]) {
		t.Error("uninstall regex must match the new verbs")
	}
}

// The match key must come from the raw command: masking rewrites path
// segments (29% of dry-run records), and a key built from the masked
// text would miss real retries.
func TestBufferKeysBeforeMasking(t *testing.T) {
	sessions, _ := sessionEnv(t)
	raw := "ls /private/tmp/claude-501/0ca03691-c10c-47d5-be8c-c747716838c1/x"
	_ = runBuffer(bashPayload("PostToolUse", "s-mask", raw, nil), "work")
	b, _ := sessionbuf.New(sessions)
	recs, _ := b.Load("s-mask")
	if len(recs) != 1 {
		t.Fatalf("want 1 record, got %d", len(recs))
	}
	if recs[0].Content == raw {
		t.Fatal("fixture must be something the masker rewrites, or this test proves nothing")
	}
	if got, want := recs[0].Outcome.MatchKey, distill.MatchKey(raw, "/repo"); got != want {
		t.Errorf("stored key %q != key of raw command %q", got, want)
	}
}

// Uninstall must remove every TBU-302 entry. Seeded with an `omcli`
// path because under `go test` os.Executable() is cmd.test, which the
// prune regex deliberately does not own; install idempotence is
// covered by the real-binary smoke instead.
func TestUninstallRemovesSessionBufferEntries(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	const bin = "/home/u/.local/bin/omcli"
	hooks := map[string]any{}
	for _, set := range []map[string]map[string]any{buildOghamHookSet("", bin), buildSessionBufferHookSet(bin)} {
		for ev, entry := range set {
			existing, _ := hooks[ev].([]any)
			hooks[ev] = append(existing, entry)
		}
	}
	data, _ := json.Marshal(map[string]any{"hooks": hooks})
	settingsPath := filepath.Join(home, ".claude", "settings.json")
	_ = os.MkdirAll(filepath.Dir(settingsPath), 0o700)
	if err := os.WriteFile(settingsPath, data, 0o600); err != nil {
		t.Fatal(err)
	}

	if err := uninstallClaudeCodeHooks(); err != nil {
		t.Fatal(err)
	}
	s, _ := readClaudeSettings()
	left, _ := s["hooks"].(map[string]any)
	for _, ev := range []string{"PostToolUse", "PostToolUseFailure", "SessionEnd"} {
		if _, ok := left[ev]; ok {
			t.Errorf("%s still present after uninstall", ev)
		}
	}
}
