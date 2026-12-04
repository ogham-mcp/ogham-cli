package cmd

import (
	"strings"
	"testing"
)

// TBU-305: --supersedes is native-only until a released Python server
// declares the argument; over --sidecar it would fail the whole call.
func TestCheckStoreRoute(t *testing.T) {
	saved := storeSupersedes
	t.Cleanup(func() { storeSupersedes = saved })

	storeSupersedes = "11111111-1111-4111-8111-111111111111"
	if err := checkStoreRoute(true); err == nil || !strings.Contains(err.Error(), "--supersedes") {
		t.Fatalf("sidecar + --supersedes: want a refusal, got %v", err)
	}
	if err := checkStoreRoute(false); err != nil {
		t.Fatalf("native + --supersedes: want nil, got %v", err)
	}

	storeSupersedes = ""
	if err := checkStoreRoute(true); err != nil {
		t.Fatalf("sidecar without --supersedes: want nil, got %v", err)
	}
}
