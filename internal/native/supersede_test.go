package native

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
)

// TBU-305: explicit supersede on store. Hermetic tests; the Postgres
// round trip lives in pg_supersede_test.go behind the pgcontainer tag.

const (
	supA = "11111111-1111-4111-8111-111111111111"
	supB = "22222222-2222-4222-8222-222222222222"
)

func TestNormalizeSupersedes(t *testing.T) {
	got, err := normalizeSupersedes([]string{supA, " " + supB + " ", strings.ToUpper(supA)})
	if err != nil {
		t.Fatalf("normalizeSupersedes: %v", err)
	}
	if len(got) != 2 || got[0] != supA || got[1] != supB {
		t.Fatalf("want [%s %s] in caller order, deduplicated, got %v", supA, supB, got)
	}

	if got, err := normalizeSupersedes(nil); err != nil || got != nil {
		t.Fatalf("nil in: want nil, nil; got %v, %v", got, err)
	}

	_, err = normalizeSupersedes([]string{"nope", supA, "also-bad"})
	if err == nil {
		t.Fatal("malformed ids: want an error")
	}
	for _, bad := range []string{"nope", "also-bad"} {
		if !strings.Contains(err.Error(), bad) {
			t.Errorf("error should name every malformed id; %q missing from %q", bad, err)
		}
	}
}

// A malformed id must stop the store before the embedder is even built:
// this config has no embedding provider, so reaching NewEmbedder would
// fail with a different error.
func TestStore_MalformedSupersedesFailsBeforeEmbedding(t *testing.T) {
	cfg := &Config{Profile: "work"}
	cfg.Database.Backend = "postgres"
	_, err := Store(context.Background(), cfg, "the replacement note", StoreOptions{Supersedes: []string{"nope"}})
	if err == nil || !strings.Contains(err.Error(), "supersedes") || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("want a supersedes error naming the id, got %v", err)
	}
}

func TestCheckSupersedesExistSupabase(t *testing.T) {
	_, cfg := newSupabaseTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/rest/v1/memories" && r.URL.Path != "/memories" {
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
		q := r.URL.Query()
		if got := q.Get("profile"); got != "eq.work" {
			t.Errorf("profile filter = %q", got)
		}
		if got := q.Get("id"); got != "in.("+supA+","+supB+")" {
			t.Errorf("id filter = %q", got)
		}
		_ = json.NewEncoder(w).Encode([]map[string]any{{"id": supA}})
	})

	err := checkSupersedesExist(context.Background(), cfg, "supabase", "work", []string{supA, supB})
	if err == nil || !strings.Contains(err.Error(), supB) || strings.Contains(err.Error(), supA) {
		t.Fatalf("want an error naming only the missing id %s, got %v", supB, err)
	}
}

func TestWriteSupersedeEdgesSupabase(t *testing.T) {
	var edges []map[string]any
	var audits int
	_, cfg := newSupabaseTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		switch {
		case strings.HasSuffix(r.URL.Path, "/memory_relationships"):
			var row map[string]any
			if err := json.Unmarshal(body, &row); err != nil {
				t.Errorf("edge body: %v (%s)", err, body)
			}
			if row["target_id"] == supB {
				w.WriteHeader(http.StatusConflict)
				_, _ = w.Write([]byte(`{"message":"duplicate key"}`))
				return
			}
			edges = append(edges, row)
			w.WriteHeader(http.StatusCreated)
		case strings.HasSuffix(r.URL.Path, "/audit_log"):
			audits++
			w.WriteHeader(http.StatusCreated)
		default:
			t.Errorf("unexpected %s %s", r.Method, r.URL.Path)
		}
	})

	written, failed := writeSupersedeEdges(context.Background(), cfg, "supabase", "new-id", "work", "cli", []string{supA, supB})

	if len(edges) != 1 {
		t.Fatalf("want 1 edge written, got %d", len(edges))
	}
	e := edges[0]
	if e["source_id"] != "new-id" || e["target_id"] != supA || e["relationship"] != "contradicts" ||
		e["created_by"] != "caller" {
		t.Errorf("edge row = %v", e)
	}
	if meta, _ := e["metadata"].(map[string]any); meta["reason"] != "explicit_supersede" {
		t.Errorf("edge metadata = %v", e["metadata"])
	}
	if len(written) != 1 || written[0] != supA {
		t.Errorf("written = %v", written)
	}
	if len(failed) != 1 || failed[0].ID != supB || failed[0].Error == "" {
		t.Errorf("failed = %+v", failed)
	}
	if audits != 1 {
		t.Errorf("want one supersede_declared audit event, got %d", audits)
	}
}
