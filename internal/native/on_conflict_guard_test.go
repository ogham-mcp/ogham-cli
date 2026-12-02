package native

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// ogham-mcp's opt-in Postgres tenant isolation widens these natural keys with
// tenant_id and keeps their constraint names. An ON CONFLICT that lists the
// columns matches no constraint under it and fails for every tenant; name the
// constraint instead (ON CONFLICT ON CONSTRAINT <name>). Mirrors ogham-mcp's
// test_python_sql_does_not_name_a_rekeyed_conflict_target_by_columns (TBU-312).
var rekeyedConflictTargets = regexp.MustCompile(
	`(?i)ON\s+CONFLICT\s*\(\s*(profile|canonical_name\s*,\s*entity_type|alias\s*,\s*profile|profile_id\s*,\s*topic_key)\s*\)`)

func TestNativeSQLNamesRekeyedConflictTargetsByConstraint(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	var offenders []string
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range rekeyedConflictTargets.FindAllString(string(b), -1) {
			offenders = append(offenders, f+": "+m)
		}
	}
	if len(offenders) > 0 {
		t.Fatalf("use ON CONFLICT ON CONSTRAINT <name> for tenant-isolated keys:\n%s",
			strings.Join(offenders, "\n"))
	}
}
