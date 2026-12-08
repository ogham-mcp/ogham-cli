package sessionbuf

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/ogham-mcp/ogham-cli/internal/native/outbox"
)

func TestAppendLoadRemove(t *testing.T) {
	b, err := New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"Bash: a", "Bash: b"} {
		if err := b.Append("sess-1", &outbox.Record{Content: c, Outcome: &outbox.Outcome{Failed: true, ErrorClass: "timeout"}}); err != nil {
			t.Fatal(err)
		}
	}
	recs, err := b.Load("sess-1")
	if err != nil || len(recs) != 2 {
		t.Fatalf("Load = %d records, %v; want 2", len(recs), err)
	}
	if recs[0].Outcome == nil || recs[0].Outcome.ErrorClass != "timeout" {
		t.Errorf("outcome did not round-trip: %+v", recs[0].Outcome)
	}
	if err := b.Remove("sess-1"); err != nil {
		t.Fatal(err)
	}
	if recs, _ := b.Load("sess-1"); len(recs) != 0 {
		t.Errorf("after Remove, Load = %d records", len(recs))
	}
}

func TestLoadMissingSessionIsEmpty(t *testing.T) {
	b, _ := New(t.TempDir())
	recs, err := b.Load("never")
	if err != nil || len(recs) != 0 {
		t.Fatalf("Load(missing) = %v, %v", recs, err)
	}
}

func TestRejectsPathEscapes(t *testing.T) {
	b, _ := New(t.TempDir())
	for _, id := range []string{"", "../x", "a/b", ".hidden", "x y"} {
		if err := b.Append(id, &outbox.Record{Content: "c"}); err != ErrBadSessionID {
			t.Errorf("Append(%q) err = %v; want ErrBadSessionID", id, err)
		}
		if err := b.Remove(id); err != ErrBadSessionID {
			t.Errorf("Remove(%q) err = %v; want ErrBadSessionID", id, err)
		}
	}
}

func TestIdle(t *testing.T) {
	root := t.TempDir()
	b, _ := New(root)
	_ = b.Append("old", &outbox.Record{Content: "c"})
	_ = b.Append("new", &outbox.Record{Content: "c"})

	past := time.Now().Add(-48 * time.Hour)
	dir := filepath.Join(root, "old")
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		_ = os.Chtimes(filepath.Join(dir, e.Name()), past, past)
	}
	_ = os.Chtimes(dir, past, past)

	idle, err := b.Idle(24 * time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if len(idle) != 1 || idle[0] != "old" {
		t.Fatalf("Idle = %v; want [old]", idle)
	}
}

// Racing distillers: exactly one wins the claim.
func TestClaimIsExclusive(t *testing.T) {
	b, _ := New(t.TempDir())
	_ = b.Append("s", &outbox.Record{Content: "c"})
	var wg sync.WaitGroup
	var mu sync.Mutex
	wins := 0
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			c, err := b.Claim("s")
			if err != nil {
				t.Error(err)
			}
			if c != nil {
				mu.Lock()
				wins++
				mu.Unlock()
			}
		}()
	}
	wg.Wait()
	if wins != 1 {
		t.Fatalf("claim winners = %d; want 1", wins)
	}
}

// An append after the claim lands in a fresh buffer, not the claimed
// one being deleted.
func TestAppendAfterClaimSurvivesRelease(t *testing.T) {
	b, _ := New(t.TempDir())
	_ = b.Append("s", &outbox.Record{Content: "before"})
	c, _ := b.Claim("s")
	_ = b.Append("s", &outbox.Record{Content: "after"})
	if recs, _ := c.Load(); len(recs) != 1 || recs[0].Content != "before" {
		t.Fatalf("claimed records = %+v", recs)
	}
	_ = c.Release()
	if recs, _ := b.Load("s"); len(recs) != 1 || recs[0].Content != "after" {
		t.Fatalf("fresh buffer = %+v", recs)
	}
	if idle, _ := b.Idle(-time.Hour); len(idle) != 1 || idle[0] != "s" {
		t.Errorf("Idle should list only the fresh buffer, got %v", idle)
	}
}

func TestStaleClaimsAreRecovered(t *testing.T) {
	root := t.TempDir()
	b, _ := New(root)
	_ = b.Append("s", &outbox.Record{Content: "c"})
	c, _ := b.Claim("s") // distiller "dies" here
	past := time.Now().Add(-48 * time.Hour)
	entries, _ := os.ReadDir(c.dir)
	for _, e := range entries {
		_ = os.Chtimes(filepath.Join(c.dir, e.Name()), past, past)
	}
	_ = os.Chtimes(c.dir, past, past)

	got, err := b.StaleClaims(24 * time.Hour)
	if err != nil || len(got) != 1 || got[0].SessionID != "s" {
		t.Fatalf("StaleClaims = %+v, %v", got, err)
	}
	if recs, _ := got[0].Load(); len(recs) != 1 {
		t.Errorf("recovered claim lost records: %d", len(recs))
	}
	if again, _ := b.StaleClaims(24 * time.Hour); len(again) != 0 {
		t.Errorf("a re-claimed buffer is fresh again, got %d", len(again))
	}
}
