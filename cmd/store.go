package cmd

import (
	"context"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/ogham-mcp/ogham-cli/internal/native"
)

var (
	storeTags         string
	storeSource       string
	storeProfile      string
	storeNativeDryRun bool
	storeSupersedes   string
	// Deprecated no-ops kept so pre-v0.5 scripts don't break:
	//   --json                     JSON is the default; flag is silent
	//   --native                   native is the default; flag is silent
	//   --native-store-preview     native is the default; flag is silent
	storeJSONDeprecated          bool
	storeNativeDeprecated        bool
	storeNativePreviewDeprecated bool
)

var storeCmd = &cobra.Command{
	Use:   "store [content]",
	Short: "Store a memory in the active profile",
	Long: `Store a memory in the active profile.

Content source:
  - positional args (joined by spaces), or
  - piped stdin if no positional arg is given --
      e.g. 'git diff | ogham store --source git-diff --tags review'
      e.g. 'echo "meeting notes..." | ogham store --tags type:notes'

The native Go pipeline (extraction -> parallel embed + search ->
surprise -> auto-link candidates -> DB write) is the default in v0.5.
Use --sidecar (or --python) to route through the Python MCP sidecar
for the full retrieval pipeline and tool-layer enrichment (contradiction
detection, compression).

  --supersedes id1,id2  marks the new memory as replacing older ones in the
             same profile: they stay stored but rank below it. Native path
             only for now; an unknown id rejects the store before any write.

  --dry-run  runs extraction + embed + search but skips the DB write,
             so you can preview what the pipeline would produce before
             committing anything.`,
	Args: cobra.ArbitraryArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		// Resolve content: positional wins, fall back to stdin when piped.
		var content string
		if len(args) > 0 {
			content = strings.TrimSpace(strings.Join(args, " "))
		} else {
			info, _ := os.Stdin.Stat()
			if info != nil && (info.Mode()&os.ModeCharDevice) != 0 {
				// Stdin is a TTY -- no pipe, user forgot to pass content.
				return fmt.Errorf("no content provided: pass as argument or pipe to stdin\n  ogham store \"your content\"\n  echo \"your content\" | ogham store")
			}
			buf, err := io.ReadAll(os.Stdin)
			if err != nil {
				return fmt.Errorf("read stdin: %w", err)
			}
			content = strings.TrimSpace(string(buf))
			if content == "" {
				return fmt.Errorf("stdin was empty; nothing to store")
			}
		}

		ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer cancel()
		ctx, cancelTimeout := context.WithTimeout(ctx, 60*time.Second)
		defer cancelTimeout()

		// --sidecar opts out of the native path and routes through the
		// Python MCP sidecar, which still owns tool-layer enrichment
		// (contradiction detection, compression) that has
		// not been absorbed yet. --legacy is a deprecated alias that
		// still works but emits a warning in PersistentPreRunE.
		if err := checkStoreRoute(useSidecar()); err != nil {
			return err
		}
		if useSidecar() {
			return runStoreSidecar(ctx, content)
		}
		return runStoreNative(ctx, content)
	},
}

// checkStoreRoute refuses flag combinations the chosen path cannot honour.
// --supersedes is native-only for now: the released Python store_memory
// does not declare the argument, and an undeclared argument fails the whole
// call (TBU-319). Widen this once a released server takes it (TBU-305).
func checkStoreRoute(sidecar bool) error {
	if sidecar && strings.TrimSpace(storeSupersedes) != "" {
		return fmt.Errorf("--supersedes is not supported with --sidecar yet; drop --sidecar to use the native path")
	}
	return nil
}

// runStoreNative runs the v0.5 native orchestrator: extraction, parallel
// embed + search, surprise scoring, auto-link candidates, backend write.
// Emits the StoreResult as JSON (default) or a terse human summary with
// --text.
func runStoreNative(ctx context.Context, content string) error {
	cfg, err := loadNativeConfig()
	if err != nil {
		return err
	}

	profile := storeProfile
	if profile == "" {
		profile = cfg.Profile
	}

	res, err := native.Store(ctx, cfg, content, native.StoreOptions{
		Tags:       splitCSV(storeTags),
		Source:     storeSource,
		Profile:    profile,
		DryRun:     storeNativeDryRun,
		Supersedes: splitCSV(storeSupersedes),
	})
	if err != nil {
		return fmt.Errorf("native store: %w", err)
	}

	if !useText() {
		return emitJSON(res)
	}

	if res.DryRun {
		fmt.Printf("[dry-run] profile=%s importance=%.3f surprise=%.3f elapsed=%s\n",
			res.Profile, res.Importance, res.Surprise, res.Elapsed)
	} else {
		fmt.Printf("Stored id=%s profile=%s importance=%.3f surprise=%.3f elapsed=%s\n",
			res.ID, res.Profile, res.Importance, res.Surprise, res.Elapsed)
	}
	if len(res.Tags) > 0 {
		fmt.Printf("  tags: %s\n", strings.Join(res.Tags, ", "))
	}
	if res.LinkError != "" {
		fmt.Printf("  auto-link failed (memory was stored): %s\n", res.LinkError)
	}
	if len(res.Supersedes) > 0 {
		fmt.Printf("  supersedes: %s\n", strings.Join(res.Supersedes, ", "))
	}
	for _, f := range res.SupersedeFailed {
		fmt.Printf("  supersede link to %s failed (memory was stored): %s\n", f.ID, f.Error)
	}
	if len(res.LinkedTo) > 0 {
		fmt.Printf("  linked to %d existing memories:\n", len(res.LinkedTo))
		for _, l := range res.LinkedTo {
			fmt.Printf("    %s  sim=%.3f\n", l.ID, l.Similarity)
		}
	}
	return nil
}

// runStoreSidecar is the --sidecar path (formerly --legacy). Keeps the
// pre-v0.5 behaviour available for anyone that depended on the sidecar's
// richer store_memory tool (contradiction linking etc.).
func runStoreSidecar(ctx context.Context, content string) error {
	noteSidecarFallback("store")

	// store_memory has no profile argument; the sidecar reads it from
	// OGHAM_PROFILE (TBU-319).
	client, err := connectSidecarWithProfile(ctx, storeProfile)
	if err != nil {
		return err
	}
	defer func() { _ = client.Close() }()

	result, err := client.CallTool(ctx, "store_memory", storeSidecarArgs(content))
	if err != nil {
		return fmt.Errorf("store_memory: %w", err)
	}

	payload, err := toolResultJSON(result)
	if err != nil {
		return err
	}
	if !useText() {
		return emitJSON(payload)
	}

	if m, ok := payload.(map[string]any); ok {
		id, _ := m["id"].(string)
		status, _ := m["status"].(string)
		switch {
		case id != "":
			fmt.Printf("Stored id=%s\n", id)
		case status != "":
			fmt.Printf("Stored status=%s\n", status)
		default:
			fmt.Println("Stored.")
		}
		return nil
	}
	fmt.Println("Stored.")
	return nil
}

// loadNativeConfig resolves the active profile's config for the native
// store path.
func loadNativeConfig() (*native.Config, error) {
	cfg, err := native.Load(native.DefaultPath())
	if err != nil {
		return nil, fmt.Errorf("load config: %w", err)
	}
	return cfg, nil
}

func init() {
	storeCmd.Flags().StringVar(&storeTags, "tags", "", "Comma-separated tags (e.g. type:decision,project:foo)")
	storeCmd.Flags().StringVar(&storeSource, "source", "", "Source label (e.g. claude-code)")
	storeCmd.Flags().StringVar(&storeProfile, "profile", "", "Profile to store in (defaults to config)")
	storeCmd.Flags().StringVar(&storeSupersedes, "supersedes", "",
		"Comma-separated IDs of memories this one replaces (same profile); they stay stored but rank below it")
	storeCmd.Flags().BoolVar(&storeNativeDryRun, "dry-run", false,
		"Run extraction + embed + surprise without the DB write. Use to preview the pipeline.")
	storeCmd.Flags().BoolVar(&storeJSONDeprecated, "json", false, "")
	storeCmd.Flags().BoolVar(&storeNativeDeprecated, "native", false, "")
	storeCmd.Flags().BoolVar(&storeNativePreviewDeprecated, "native-store-preview", false, "")
	_ = storeCmd.Flags().MarkHidden("json")
	_ = storeCmd.Flags().MarkHidden("native")
	_ = storeCmd.Flags().MarkHidden("native-store-preview")
	rootCmd.AddCommand(storeCmd)
}

// storeSidecarArgs builds the store_memory arguments for the --sidecar path.
// Every key must be in sidecar.CLIToolArgs["store_memory"].
func storeSidecarArgs(content string) map[string]any {
	toolArgs := map[string]any{"content": content}
	if tags := splitCSV(storeTags); tags != nil {
		toolArgs["tags"] = tags
	}
	if storeSource != "" {
		toolArgs["source"] = storeSource
	}
	return toolArgs
}
