package mcpserver

import (
	"context"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/ogham-mcp/ogham-cli/internal/native"
)

// TBU-318: the Python server (FastMCP 4) titles every tool from its name.
// `ogham serve` mixes native Go tools with proxied Python ones, so the
// native ones follow the same rule or a client sees half its tools untitled.
func TestToolTitle_MatchesFastMCP(t *testing.T) {
	for name, want := range map[string]string{
		"store_memory":                     "Store Memory",
		"re_embed_all":                     "Re Embed All",
		"import_claude_code_memories_tool": "Import Claude Code Memories Tool",
		"get_config":                       "Get Config",
	} {
		if got := toolTitle(name); got != want {
			t.Errorf("toolTitle(%q) = %q, want %q", name, got, want)
		}
	}
}

func TestRegisterNativeTools_EveryToolHasATitle(t *testing.T) {
	server := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	names := RegisterNativeTools(server, &native.Config{})

	ct, st := mcp.NewInMemoryTransports()
	ctx := context.Background()
	ss, err := server.Connect(ctx, st, nil)
	if err != nil {
		t.Fatalf("server connect: %v", err)
	}
	defer func() { _ = ss.Close() }()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "c", Version: "1"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatalf("client connect: %v", err)
	}
	defer func() { _ = cs.Close() }()

	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatalf("list tools: %v", err)
	}
	if len(res.Tools) != len(names) {
		t.Fatalf("listed %d tools, registered %d", len(res.Tools), len(names))
	}
	for _, tool := range res.Tools {
		if tool.Title != toolTitle(tool.Name) {
			t.Errorf("%s: title %q, want %q", tool.Name, tool.Title, toolTitle(tool.Name))
		}
	}
}
