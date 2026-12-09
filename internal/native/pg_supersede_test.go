//go:build pgcontainer

// TBU-305 against real Postgres: the edge row the native store writes for
// --supersedes, and the checks that stop a store before anything is written.

package native

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

type supersedeEdge struct {
	Relationship, CreatedBy, Reason string
	Strength                        float64
}

func supersedeEdgesFrom(t *testing.T, cfg *Config, source string) map[string]supersedeEdge {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, cfg.Database.URL)
	if err != nil {
		t.Fatalf("edges connect: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	rows, err := conn.Query(ctx, `
SELECT target_id::text, relationship::text, created_by, coalesce(metadata->>'reason', ''), strength::float8
  FROM memory_relationships WHERE source_id = $1::uuid AND relationship = 'contradicts'`, source)
	if err != nil {
		t.Fatalf("edges query: %v", err)
	}
	defer rows.Close()
	out := map[string]supersedeEdge{}
	for rows.Next() {
		var target string
		var e supersedeEdge
		if err := rows.Scan(&target, &e.Relationship, &e.CreatedBy, &e.Reason, &e.Strength); err != nil {
			t.Fatalf("edges scan: %v", err)
		}
		out[target] = e
	}
	return out
}

func memoryCount(t *testing.T, cfg *Config) int {
	t.Helper()
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, cfg.Database.URL)
	if err != nil {
		t.Fatalf("count connect: %v", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	var n int
	if err := conn.QueryRow(ctx, `SELECT count(*) FROM memories`).Scan(&n); err != nil {
		t.Fatalf("count: %v", err)
	}
	return n
}

func TestPG_Store_SupersedesWritesCallerEdge(t *testing.T) {
	cfg := storeCfg(t, "work", unitVec512(1))
	resetMemories(t, cfg)
	old := seedWithVec(t, cfg, "work", "release builds publish from the laptop", unitVec512(7))

	res, err := Store(context.Background(), cfg, "release builds publish from the OIDC workflow",
		StoreOptions{Source: "cli", Supersedes: []string{strings.ToUpper(old)}})
	if err != nil {
		t.Fatalf("Store: %v", err)
	}

	edges := supersedeEdgesFrom(t, cfg, res.ID)
	want := supersedeEdge{Relationship: "contradicts", CreatedBy: "caller", Reason: "explicit_supersede", Strength: 1}
	if got, ok := edges[old]; !ok || got != want || len(edges) != 1 {
		t.Fatalf("edges from new memory: want {%s: %+v}, got %+v", old, want, edges)
	}
	if len(res.Supersedes) != 1 || res.Supersedes[0] != old || len(res.SupersedeFailed) != 0 {
		t.Errorf("result: supersedes=%v failed=%+v", res.Supersedes, res.SupersedeFailed)
	}
}

func TestPG_Store_SupersedesRejectsUnknownOrOtherProfile(t *testing.T) {
	cfg := storeCfg(t, "work", unitVec512(1))
	resetMemories(t, cfg)
	elsewhere := seedWithVec(t, cfg, "personal", "a memory in another profile", unitVec512(7))
	missing := "44444444-4444-4444-8444-444444444444"
	before := memoryCount(t, cfg)

	_, err := Store(context.Background(), cfg, "the replacement note",
		StoreOptions{Source: "cli", Supersedes: []string{elsewhere, missing}})
	if err == nil {
		t.Fatal("want an error for ids not in the profile")
	}
	for _, id := range []string{elsewhere, missing} {
		if !strings.Contains(err.Error(), id) {
			t.Errorf("error should name %s: %v", id, err)
		}
	}
	if after := memoryCount(t, cfg); after != before {
		t.Fatalf("rejected store wrote a memory: count %d -> %d", before, after)
	}
}

// Break-the-fix control: the same store without Supersedes writes no
// contradicts edge, so the edge above comes from the option.
func TestPG_Store_NoSupersedesNoCallerEdge(t *testing.T) {
	cfg := storeCfg(t, "work", unitVec512(1))
	resetMemories(t, cfg)
	seedWithVec(t, cfg, "work", "release builds publish from the laptop", unitVec512(7))

	res, err := Store(context.Background(), cfg, "release builds publish from the OIDC workflow", StoreOptions{Source: "cli"})
	if err != nil {
		t.Fatalf("Store: %v", err)
	}
	if edges := supersedeEdgesFrom(t, cfg, res.ID); len(edges) != 0 {
		t.Fatalf("want no contradicts edge, got %+v", edges)
	}
	if res.Supersedes != nil {
		t.Errorf("Supersedes should be absent, got %v", res.Supersedes)
	}
}
