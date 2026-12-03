package cmd

import (
	"context"
	"fmt"
	"os/signal"
	"syscall"
	"time"

	"github.com/ogham-mcp/ogham-cli/internal/native"
	"github.com/spf13/cobra"
)

var (
	listLimit   int
	listProfile string
	listSource  string
	listTags    string
	// Deprecated: kept as silent no-ops so pre-rc4 scripts keep working.
	// JSON is now the default (use --text), native is now the default
	// (use --sidecar to opt out).
	listJSONDeprecated   bool
	listNativeDeprecated bool
)

var listCmd = &cobra.Command{
	Use:   "list",
	Short: "List recent memories",
	Long: `Return the most recent memories from the active profile.

Default path: native Go, connects to Postgres directly via pgx or
Supabase PostgREST. Requires DATABASE_URL or [database] url in
config.toml.
--sidecar path: calls the Python MCP sidecar's list_recent tool (useful
if you want the full retrieval pipeline around a list op).`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer cancel()
		ctx, cancelTimeout := context.WithTimeout(ctx, 30*time.Second)
		defer cancelTimeout()

		if useSidecar() {
			return runListSidecar(ctx)
		}
		return runListNative(ctx)
	},
}

func runListNative(ctx context.Context) error {
	cfg, err := native.Load(native.DefaultPath())
	if err != nil {
		return err
	}
	if listProfile != "" {
		cfg.Profile = listProfile
	}
	memories, err := native.List(ctx, cfg, native.ListOptions{
		Limit:  listLimit,
		Source: listSource,
		Tags:   splitCSV(listTags),
	})
	if err != nil {
		return err
	}

	if !useText() {
		return emitJSON(memories)
	}
	if len(memories) == 0 {
		fmt.Println("No memories.")
		return nil
	}
	for i, m := range memories {
		printNativeMemory(i+1, m)
	}
	return nil
}

func runListSidecar(ctx context.Context) error {
	// list_recent has no profile argument; the sidecar reads it from
	// OGHAM_PROFILE (TBU-319).
	client, err := connectSidecarWithProfile(ctx, listProfile)
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()

	result, err := client.CallTool(ctx, "list_recent", listSidecarArgs())
	if err != nil {
		return fmt.Errorf("list_recent: %w", err)
	}

	payload, err := toolResultJSON(result)
	if err != nil {
		return err
	}
	if !useText() {
		return emitJSON(payload)
	}

	mems := extractMemories(payload)
	if len(mems) == 0 {
		fmt.Println("No memories.")
		return nil
	}
	for i, m := range mems {
		printMemoryMap(i+1, m)
	}
	return nil
}

func init() {
	listCmd.Flags().IntVar(&listLimit, "limit", 20, "Maximum number of memories to list")
	listCmd.Flags().StringVar(&listProfile, "profile", "", "Profile to list from (defaults to config)")
	listCmd.Flags().StringVar(&listSource, "source", "", "Filter by source label (e.g. claude-code, hook:post-tool)")
	listCmd.Flags().StringVar(&listTags, "tags", "", "Filter by any of these comma-separated tags")
	// Deprecated aliases kept silent so pre-rc4 scripts don't error.
	listCmd.Flags().BoolVar(&listJSONDeprecated, "json", false, "")
	listCmd.Flags().BoolVar(&listNativeDeprecated, "native", false, "")
	_ = listCmd.Flags().MarkHidden("json")
	_ = listCmd.Flags().MarkHidden("native")
	rootCmd.AddCommand(listCmd)
}

// listSidecarArgs builds the list_recent arguments for the --sidecar path.
// Every key must be in sidecar.CLIToolArgs["list_recent"].
func listSidecarArgs() map[string]any {
	toolArgs := map[string]any{"limit": listLimit}
	if listSource != "" {
		toolArgs["source"] = listSource
	}
	if tags := splitCSV(listTags); tags != nil {
		toolArgs["tags"] = tags
	}
	return toolArgs
}
