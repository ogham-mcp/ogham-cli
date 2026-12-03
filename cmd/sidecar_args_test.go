package cmd

import (
	"sort"
	"testing"

	"github.com/ogham-mcp/ogham-cli/internal/sidecar"
)

// TBU-319: every argument the --sidecar paths send must be one the Python
// tool declares, or the whole call fails. sidecar.CLIToolArgs is the list;
// TestLiveSidecar checks it against the real server, this checks the CLI
// against it. Flags are all set so every optional key is built.
func TestSidecarArgs_StayInsideTheDeclaredSchema(t *testing.T) {
	saved := []any{storeTags, storeSource, storeProfile, listLimit, listSource, listTags, listProfile, searchLimit, searchTags, searchProfile}
	t.Cleanup(func() {
		storeTags, storeSource, storeProfile = saved[0].(string), saved[1].(string), saved[2].(string)
		listLimit, listSource, listTags, listProfile = saved[3].(int), saved[4].(string), saved[5].(string), saved[6].(string)
		searchLimit, searchTags, searchProfile = saved[7].(int), saved[8].(string), saved[9].(string)
	})
	storeTags, storeSource, storeProfile = "a,b", "cli", "other"
	listLimit, listSource, listTags, listProfile = 3, "cli", "a", "other"
	searchLimit, searchTags, searchProfile = 5, "a", "other"

	for _, tc := range []struct {
		tool string
		args map[string]any
	}{
		{"store_memory", storeSidecarArgs("hello")},
		{"list_recent", listSidecarArgs()},
		{"hybrid_search", searchSidecarArgs("q")},
	} {
		allowed, ok := sidecar.CLIToolArgs[tc.tool]
		if !ok {
			t.Fatalf("%s missing from sidecar.CLIToolArgs", tc.tool)
		}
		set := map[string]bool{}
		for _, a := range allowed {
			set[a] = true
		}
		var got []string
		for k := range tc.args {
			got = append(got, k)
			if !set[k] {
				t.Errorf("%s: sends %q, which the tool does not declare", tc.tool, k)
			}
		}
		sort.Strings(got)
		if len(got) != len(allowed) {
			t.Errorf("%s: built %v with every flag set, table allows %v", tc.tool, got, allowed)
		}
	}
}
