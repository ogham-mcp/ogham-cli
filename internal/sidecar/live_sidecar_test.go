package sidecar

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestLiveSidecar speaks MCP to a real Python Ogham server (TBU-318).
//
// The mock-server tests pin the Go side of the contract; this one checks the
// Go client against whatever ogham-mcp release the sidecar would actually
// run, so a server upgrade (FastMCP 4, MCP 2026-07-28) that the CLI cannot
// talk to fails here rather than on a user's machine.
//
// Opt-in: set OGHAM_SIDECAR_LIVE_CMD to the server command, e.g.
//
//	OGHAM_SIDECAR_LIVE_CMD="uv tool run --python 3.13 --from ogham-mcp[postgres] ogham serve"
//
// CI runs testdata/serve_no_db.py instead of `ogham serve`, so no database
// is needed to negotiate and list. Tool calls run only when DATABASE_URL is
// set (point it at a scratch database). OGHAM_SIDECAR_EXPECT_PROTOCOL, if
// set, must equal the negotiated protocol version.
func TestLiveSidecar(t *testing.T) {
	cmdline := strings.Fields(os.Getenv("OGHAM_SIDECAR_LIVE_CMD"))
	if len(cmdline) == 0 {
		t.Skip("OGHAM_SIDECAR_LIVE_CMD not set; skipping live sidecar test")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()

	c := New(Options{Command: cmdline[0], Args: cmdline[1:]})
	if err := c.Connect(ctx); err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() { _ = c.Close() })

	c.mu.Lock()
	init := c.session.InitializeResult()
	c.mu.Unlock()
	if init == nil {
		t.Fatal("no initialize/discover result on the session")
	}
	t.Logf("negotiated protocol %s, server %s %s",
		init.ProtocolVersion, init.ServerInfo.Name, init.ServerInfo.Version)
	if want := os.Getenv("OGHAM_SIDECAR_EXPECT_PROTOCOL"); want != "" && init.ProtocolVersion != want {
		t.Errorf("negotiated protocol %q, want %q", init.ProtocolVersion, want)
	}

	tools, err := c.ListTools(ctx)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	byName := map[string]*mcp.Tool{}
	for _, tool := range tools {
		byName[tool.Name] = tool
		if tool.InputSchema == nil {
			t.Errorf("tool %s has no input schema", tool.Name)
		}
	}
	t.Logf("%d tools listed", len(tools))
	// The tools the cmd/ package calls on the sidecar by name, and the
	// arguments it sends them (CLIToolArgs). A rename of either on the
	// Python side breaks those commands, and an argument the tool does not
	// declare fails the whole call (TBU-319), so check both by name.
	for name, args := range CLIToolArgs {
		tool, ok := byName[name]
		if !ok {
			t.Errorf("sidecar does not list %s", name)
			continue
		}
		props := schemaProperties(t, tool)
		for _, a := range args {
			if !props[a] {
				t.Errorf("%s: the CLI sends %q, which the server's input schema does not declare", name, a)
			}
		}
	}

	if os.Getenv("DATABASE_URL") == "" {
		t.Log("DATABASE_URL not set; skipping tool calls")
		return
	}
	for _, call := range []struct {
		name string
		args map[string]any
	}{
		{"health_check", map[string]any{}},
		{"list_recent", map[string]any{"limit": 1}},
	} {
		res, err := c.CallTool(ctx, call.name, call.args)
		if err != nil {
			t.Errorf("%s: %v", call.name, err)
			continue
		}
		if res.IsError {
			t.Errorf("%s returned a tool error: %+v", call.name, res.Content)
		}
	}
}

// schemaProperties returns the property names of a tool's input schema.
// The client side decodes InputSchema as an untyped value, so round-trip it
// through JSON rather than assume a concrete type.
func schemaProperties(t *testing.T, tool *mcp.Tool) map[string]bool {
	t.Helper()
	raw, err := json.Marshal(tool.InputSchema)
	if err != nil {
		t.Fatalf("%s: marshal input schema: %v", tool.Name, err)
	}
	var schema struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("%s: decode input schema: %v", tool.Name, err)
	}
	props := map[string]bool{}
	for k := range schema.Properties {
		props[k] = true
	}
	return props
}
