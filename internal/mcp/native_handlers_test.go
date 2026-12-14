package mcpserver

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/ogham-mcp/ogham-cli/internal/native"
)

// Argument-boundary tests for the v0.7 Batch A tool handlers. The
// handlers route into native.*, which needs a real DB; those paths are
// covered by the live-tagged smoke + CLI integration tests. What this
// file guards is the cheap boundary: missing/malformed args must surface
// as CallToolResult.IsError=true without a transport error.

func callHandler(t *testing.T, h mcp.ToolHandler, args string) *mcp.CallToolResult {
	t.Helper()
	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{
		Arguments: json.RawMessage(args),
	}}
	res, err := h(context.Background(), req)
	if err != nil {
		t.Fatalf("transport err: %v", err)
	}
	if res == nil {
		t.Fatal("nil result")
	}
	return res
}

func errorText(t *testing.T, res *mcp.CallToolResult) string {
	t.Helper()
	if !res.IsError {
		t.Fatalf("expected IsError=true; got %+v", res)
	}
	if len(res.Content) == 0 {
		t.Fatal("error result has no content")
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("error content not TextContent: %T", res.Content[0])
	}
	return tc.Text
}

func TestDeleteHandler_RequiresID(t *testing.T) {
	// Empty cfg is fine -- we short-circuit on the empty id before
	// touching the DB.
	h := BuildNativeDeleteHandler(&native.Config{})
	res := callHandler(t, h, `{}`)
	if txt := errorText(t, res); !strings.Contains(txt, "id is required") {
		t.Errorf("want 'id is required' in %q", txt)
	}
}

func TestDeleteHandler_MalformedArgs(t *testing.T) {
	h := BuildNativeDeleteHandler(&native.Config{})
	res := callHandler(t, h, `not json`)
	if txt := errorText(t, res); !strings.Contains(txt, "parse arguments") {
		t.Errorf("want parse error in %q", txt)
	}
}

func TestSetProfileTTLHandler_RequiresProfile(t *testing.T) {
	h := BuildNativeSetProfileTTLHandler(&native.Config{})
	res := callHandler(t, h, `{"ttl_days":7}`)
	if txt := errorText(t, res); !strings.Contains(txt, "profile is required") {
		t.Errorf("want 'profile is required' in %q", txt)
	}
}

func TestSetProfileTTLHandler_ClearOverridesTTL(t *testing.T) {
	// clear=true must win over ttl_days so callers toggling the flag
	// don't accidentally keep a stale ttl. We can't verify the DB side
	// without a live backend, but we can confirm the argument path
	// doesn't error out on the short-circuits before hitting native.
	//
	// The handler will hit ResolveBackend() with an empty config, which
	// returns an error -- that error surfaces as IsError=true. We just
	// verify it's NOT the "profile is required" error, proving that
	// clear + ttl_days path got through the argument validation.
	h := BuildNativeSetProfileTTLHandler(&native.Config{})
	res := callHandler(t, h, `{"profile":"work","ttl_days":7,"clear":true}`)
	txt := errorText(t, res)
	if strings.Contains(txt, "profile is required") {
		t.Errorf("should have passed arg validation; got %q", txt)
	}
}

func TestListProfilesHandler_EmptyArgsOK(t *testing.T) {
	// list_profiles takes no arguments. An empty payload must not fail
	// on argument parsing -- only on the downstream DB call.
	h := BuildNativeListProfilesHandler(&native.Config{})
	res := callHandler(t, h, ``)
	// Empty config -> native.ListProfiles returns a backend-resolution
	// error. We just verify it's not a parse error.
	txt := errorText(t, res)
	if strings.Contains(txt, "parse arguments") {
		t.Errorf("empty args should parse cleanly; got %q", txt)
	}
}

func TestCleanupHandler_EmptyArgsUsesConfigProfile(t *testing.T) {
	h := BuildNativeCleanupHandler(&native.Config{})
	res := callHandler(t, h, `{}`)
	txt := errorText(t, res)
	if strings.Contains(txt, "parse arguments") {
		t.Errorf("empty args should parse cleanly; got %q", txt)
	}
}

// --- reinforce / contradict strength range tests --------------------------
//
// Parity with Python (src/ogham/tools/memory.py):
//   reinforce: 0 < strength <= 1.0   (exclusive lower, inclusive upper)
//   contradict: 0 <= strength < 1.0  (inclusive lower, exclusive upper)
//
// The boundaries matter: a caller passing strength=0 to reinforce or
// strength=1.0 to contradict would silently coerce in Python. We reject
// with a clear message instead.

func TestReinforceHandler_RequiresID(t *testing.T) {
	h := BuildNativeReinforceHandler(&native.Config{})
	res := callHandler(t, h, `{}`)
	if txt := errorText(t, res); !strings.Contains(txt, "memory_id is required") {
		t.Errorf("want 'memory_id is required' in %q", txt)
	}
}

func TestReinforceHandler_RejectsStrengthOutOfRange(t *testing.T) {
	h := BuildNativeReinforceHandler(&native.Config{})
	// strength=1.1 is above the inclusive upper bound.
	res := callHandler(t, h, `{"memory_id":"abc","strength":1.1}`)
	if txt := errorText(t, res); !strings.Contains(txt, "strength must be in (0.0, 1.0]") {
		t.Errorf("want strength-range error; got %q", txt)
	}
	// strength=-0.5 is below the exclusive lower bound.
	res = callHandler(t, h, `{"memory_id":"abc","strength":-0.5}`)
	if txt := errorText(t, res); !strings.Contains(txt, "strength must be in (0.0, 1.0]") {
		t.Errorf("want strength-range error; got %q", txt)
	}
}

func TestReinforceHandler_DefaultStrengthSkipsValidation(t *testing.T) {
	// strength omitted -> should default to 0.85 and proceed into the DB
	// path (which errors because empty cfg has no backend). We just verify
	// we don't block on strength validation.
	h := BuildNativeReinforceHandler(&native.Config{})
	res := callHandler(t, h, `{"memory_id":"abc"}`)
	txt := errorText(t, res)
	if strings.Contains(txt, "strength must be in") {
		t.Errorf("default strength should pass validation; got %q", txt)
	}
}

func TestContradictHandler_RequiresID(t *testing.T) {
	h := BuildNativeContradictHandler(&native.Config{})
	res := callHandler(t, h, `{}`)
	if txt := errorText(t, res); !strings.Contains(txt, "memory_id is required") {
		t.Errorf("want 'memory_id is required' in %q", txt)
	}
}

func TestContradictHandler_RejectsStrengthAtUpperBound(t *testing.T) {
	// 1.0 is the exclusive upper bound for contradict (Python rejects it).
	h := BuildNativeContradictHandler(&native.Config{})
	res := callHandler(t, h, `{"memory_id":"abc","strength":1.0}`)
	if txt := errorText(t, res); !strings.Contains(txt, "strength must be in [0.0, 1.0)") {
		t.Errorf("want strength-range error; got %q", txt)
	}
}

// --- Batch C stats / config handler tests ---------------------------------
//
// DB-backed round-trips defer to the live-tagged pass. We verify argument
// parsing and the redaction boundary -- the things that break silently
// in prod if regressed.

func TestGetConfigHandler_RedactsSecrets(t *testing.T) {
	cfg := &native.Config{
		Profile: "work",
	}
	cfg.Embedding.Provider = "openai"
	cfg.Embedding.APIKey = "sk-super-secret-12345"
	cfg.Embedding.Dimension = 512
	cfg.Database.URL = "postgres://user:s3cret@host:5432/db"

	h := BuildNativeGetConfigHandler(cfg)
	res := callHandler(t, h, `{}`)
	if res.IsError {
		t.Fatalf("unexpected error: %+v", res)
	}
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("content not TextContent: %T", res.Content[0])
	}
	body := tc.Text
	// Redaction markers should appear. The full secret must not.
	if strings.Contains(body, "sk-super-secret-12345") {
		t.Error("API key leaked verbatim into config result")
	}
	if strings.Contains(body, "s3cret") {
		t.Error("URL password leaked verbatim into config result")
	}
}

func TestGetConfigHandler_EmptyArgsOK(t *testing.T) {
	h := BuildNativeGetConfigHandler(&native.Config{Profile: "default"})
	res := callHandler(t, h, ``)
	if res.IsError {
		t.Errorf("empty-args get_config should not error: %+v", res)
	}
}

func TestGetStatsHandler_EmptyArgsReachesBackend(t *testing.T) {
	// Empty cfg -> ResolveBackend errors. We verify the handler routes
	// to it (not a parse error short-circuit above).
	h := BuildNativeGetStatsHandler(&native.Config{})
	res := callHandler(t, h, `{}`)
	txt := errorText(t, res)
	if strings.Contains(txt, "parse arguments") {
		t.Errorf("empty args should parse cleanly; got %q", txt)
	}
}

// --- switch_profile / current_profile handler tests ----------------------

func TestSwitchProfileHandler_RequiresProfile(t *testing.T) {
	// Need a fake HOME so the test can't pollute the user's real
	// ~/.ogham/active_profile.
	t.Setenv("HOME", t.TempDir())
	h := BuildNativeSwitchProfileHandler(&native.Config{Profile: "before"})
	res := callHandler(t, h, `{}`)
	if txt := errorText(t, res); !strings.Contains(txt, "profile is required") {
		t.Errorf("want 'profile is required' in %q", txt)
	}
}

func TestSwitchProfileHandler_UpdatesCfgInProcess(t *testing.T) {
	// Verify the handler mutates cfg.Profile so the very next tool call
	// in the same MCP session sees the switch without having to re-read
	// the sentinel file. The sentinel also gets written (for external
	// CLI processes), but that's covered by the active_profile unit
	// tests -- here we just care about the in-process side.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("OGHAM_PROFILE", "")
	cfg := &native.Config{Profile: "old"}
	h := BuildNativeSwitchProfileHandler(cfg)

	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{
		Arguments: json.RawMessage(`{"profile":"work"}`),
	}}
	res, err := h(context.Background(), req)
	if err != nil {
		t.Fatalf("handler err: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %+v", res)
	}
	if cfg.Profile != "work" {
		t.Errorf("cfg.Profile not updated in-process: got %q, want work", cfg.Profile)
	}
}

func TestSwitchProfileHandler_WinsOverOghamProfileEnv(t *testing.T) {
	// TBU-341: with OGHAM_PROFILE set, the switch used to report success and
	// leave ActiveProfile on the env value.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("OGHAM_PROFILE", "from-env")
	cfg := &native.Config{Profile: "old"}
	h := BuildNativeSwitchProfileHandler(cfg)
	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{
		Arguments: json.RawMessage(`{"profile":"session"}`),
	}}
	res, err := h(context.Background(), req)
	if err != nil || res.IsError {
		t.Fatalf("handler failed: err=%v res=%+v", err, res)
	}
	if got := native.ActiveProfile(cfg); got != "session" {
		t.Errorf("after switch with OGHAM_PROFILE set: want session, got %q", got)
	}
}

func TestCurrentProfileHandler_ReadsActiveResolution(t *testing.T) {
	// Empty args + nil cfg still returns a result -- the handler walks
	// the precedence chain and lands on "default" as the terminal
	// fallback. This keeps MCP clients from seeing an error in the
	// brand-new-install case.
	t.Setenv("HOME", t.TempDir())
	t.Setenv("OGHAM_PROFILE", "")
	h := BuildNativeCurrentProfileHandler(&native.Config{})
	req := &mcp.CallToolRequest{Params: &mcp.CallToolParamsRaw{}}
	res, err := h(context.Background(), req)
	if err != nil {
		t.Fatalf("handler err: %v", err)
	}
	if res.IsError {
		t.Fatalf("unexpected tool error: %+v", res)
	}
	// The result body is a json-encoded {"profile":"default"} string.
	tc, ok := res.Content[0].(*mcp.TextContent)
	if !ok {
		t.Fatalf("content not TextContent: %T", res.Content[0])
	}
	if !strings.Contains(tc.Text, `"profile": "default"`) {
		t.Errorf("want default profile in result; got %q", tc.Text)
	}
}

func TestUpdateHandler_RequiresID(t *testing.T) {
	h := BuildNativeUpdateHandler(&native.Config{})
	res := callHandler(t, h, `{"content":"hi"}`)
	if txt := errorText(t, res); !strings.Contains(txt, "memory_id is required") {
		t.Errorf("want 'memory_id is required' in %q", txt)
	}
}

func TestUpdateHandler_RejectsEmptyUpdate(t *testing.T) {
	// Python raises ValueError("No updates provided"); we surface the
	// same as a tool-level error so malformed callers don't silently
	// touch updated_at for no reason.
	h := BuildNativeUpdateHandler(&native.Config{})
	res := callHandler(t, h, `{"memory_id":"abc"}`)
	if txt := errorText(t, res); !strings.Contains(txt, "no fields to update") {
		t.Errorf("want 'no fields to update' in %q", txt)
	}
}

func TestUpdateHandler_EmptyTagsIsExplicitClear(t *testing.T) {
	// "tags": [] must be treated as "clear the tags", not "omitted".
	// This test confirms the nil-vs-empty distinction survives the JSON
	// boundary. We can't verify the SQL without a live DB, but we can
	// confirm we don't hit the "no fields" short-circuit.
	h := BuildNativeUpdateHandler(&native.Config{})
	res := callHandler(t, h, `{"memory_id":"abc","tags":[]}`)
	txt := errorText(t, res)
	if strings.Contains(txt, "no fields to update") {
		t.Errorf("empty tags should count as an update; got %q", txt)
	}
}

func TestUpdateHandler_EmptyStringContentIsAChange(t *testing.T) {
	// "content": "" must be treated as "set content to empty string",
	// not "omitted". *string pointer semantics make this work.
	h := BuildNativeUpdateHandler(&native.Config{})
	res := callHandler(t, h, `{"memory_id":"abc","content":""}`)
	txt := errorText(t, res)
	if strings.Contains(txt, "no fields to update") {
		t.Errorf("empty-string content should count as an update; got %q", txt)
	}
}

func TestContradictHandler_AcceptsZeroStrengthExplicitly(t *testing.T) {
	// strength=0.0 is the inclusive lower bound. With the JSON default
	// zero-value we can't distinguish "unset" from "explicit 0", so we
	// treat a zero as "use default" -- Python's behaviour (Python uses
	// None default; Go's zero-value pattern collapses to the same thing).
	// This test confirms that doesn't spuriously fail with an out-of-range
	// message. The downstream DB call will error on empty cfg, but the
	// strength path must be clean.
	h := BuildNativeContradictHandler(&native.Config{})
	res := callHandler(t, h, `{"memory_id":"abc","strength":0.0}`)
	txt := errorText(t, res)
	if strings.Contains(txt, "strength must be in") {
		t.Errorf("zero strength should default, not fail validation; got %q", txt)
	}
}
