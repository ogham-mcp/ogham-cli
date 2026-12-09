package distill

import (
	"strings"

	"github.com/ogham-mcp/ogham-cli/internal/native/filters"
	"testing"
	"time"
)

var t0 = time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

func ev(min int, cmd string, failed bool, class string) Event {
	return Event{At: t0.Add(time.Duration(min) * time.Minute), Command: cmd, Key: MatchKey(cmd, "/repo"), Failed: failed, ErrClass: class}
}

func TestMatchKeyStripsLeadingCdAndEnv(t *testing.T) {
	a := MatchKey("cd /repo && go test ./...", "/elsewhere")
	b := MatchKey("go test ./... -run X", "/repo")
	if a != b {
		t.Errorf("a cd to the same directory should not change the key: %q vs %q", a, b)
	}
	if MatchKey("FOO=1 BAR=2 go test ./...", "/repo") != b {
		t.Error("env assignments should not change the key")
	}
	if MatchKey("export X=1; cd /repo; go test ./...", "/x") != b {
		t.Error("export/cd chain should not change the key")
	}
	// The dry-run false positives: same cd, different program.
	if MatchKey("cd /repo && bd close mac-1", "/repo") == MatchKey("cd /repo && for id in a b; do bd close $id; done", "/repo") {
		t.Error("different programs after the same cd must not match")
	}
}

func TestMatchKeyIsOpaque(t *testing.T) {
	k := MatchKey("curl -H 'Authorization: Bearer sk-secret' https://x", "/repo")
	if strings.Contains(k, "sk-secret") || strings.Contains(k, "curl") {
		t.Errorf("key must not carry command text: %q", k)
	}
}

func TestErrorThenFix(t *testing.T) {
	got := Distill([]Event{
		ev(0, "go test ./pkg", true, "test failure"),
		ev(1, "ls", false, ""),
		ev(3, "go test ./pkg -run Foo", false, ""),
	})
	if len(got) != 1 || got[0].Rule != RuleErrorThenFix {
		t.Fatalf("want one error-then-fix, got %+v", got)
	}
	c := got[0].Content
	for _, want := range []string{"test failure", "go test ./pkg", "go test ./pkg -run Foo"} {
		if !strings.Contains(c, want) {
			t.Errorf("content %q missing %q", c, want)
		}
	}
}

func TestRepeatedFailuresThenFixIsOnePromotion(t *testing.T) {
	got := Distill([]Event{
		ev(0, "make build", true, "syntax error"),
		ev(1, "make build", true, "syntax error"),
		ev(2, "make build", false, ""),
	})
	if len(got) != 1 || got[0].Rule != RuleErrorThenFix || !strings.Contains(got[0].Content, "2 times") {
		t.Fatalf("want one error-then-fix noting 2 failures, got %+v", got)
	}
}

func TestRepeatedFailuresWithoutFix(t *testing.T) {
	got := Distill([]Event{
		ev(0, "ssh box uptime", true, "network error"),
		ev(5, "ssh box uptime", true, "network error"),
	})
	if len(got) != 1 || got[0].Rule != RuleRepeatedFailure {
		t.Fatalf("want one repeated-failure, got %+v", got)
	}
}

// The distiller must be able to output nothing: a single failure that
// was never retried is not a lesson.
func TestLoneFailureIsDropped(t *testing.T) {
	if got := Distill([]Event{ev(0, "go vet ./...", true, "usage error")}); len(got) != 0 {
		t.Fatalf("want nothing, got %+v", got)
	}
}

func TestUnexplainedFailuresAreDropped(t *testing.T) {
	got := Distill([]Event{
		ev(0, "./run.sh", true, "exit 1"),
		ev(1, "./run.sh", true, "exit 1"),
		ev(2, "./run.sh", false, ""),
	})
	if len(got) != 0 {
		t.Fatalf("a failure with no reason is not a lesson, got %+v", got)
	}
}

func TestInterruptsAreNotFailures(t *testing.T) {
	e1 := ev(0, "sleep 100", true, "")
	e1.Interrupted = true
	e2 := e1
	e2.At = e2.At.Add(time.Minute)
	if got := Distill([]Event{e1, e2, ev(2, "sleep 1", false, "")}); len(got) != 0 {
		t.Fatalf("user interrupts must not promote, got %+v", got)
	}
}

func TestFixOutsideWindowDoesNotPair(t *testing.T) {
	got := Distill([]Event{
		ev(0, "npm run lint", true, "syntax error"),
		ev(0+int(Window/time.Minute)+1, "npm run lint", false, ""),
	})
	if len(got) != 0 {
		t.Fatalf("a success long after is not a fix, got %+v", got)
	}
}

func TestOrderIndependentInput(t *testing.T) {
	got := Distill([]Event{
		ev(3, "go test ./pkg -run Foo", false, ""),
		ev(0, "go test ./pkg", true, "test failure"),
	})
	if len(got) != 1 {
		t.Fatalf("events arrive unordered from the buffer; want 1 promotion, got %+v", got)
	}
}

func TestLongCommandsAreTruncated(t *testing.T) {
	long := "python3 -c '" + strings.Repeat("x", 1000) + "'"
	got := Distill([]Event{ev(0, long, true, "syntax error"), ev(1, long, false, "")})
	if len(got) != 1 || len(got[0].Content) > 600 {
		t.Fatalf("content should be bounded, got len %d", len(got[0].Content))
	}
}

func TestMatchKeyIncludesDirectory(t *testing.T) {
	if MatchKey("make test", "/a") == MatchKey("make test", "/b") {
		t.Error("same command in different directories must not match")
	}
	if MatchKey("cd /a && make test", "/x") == MatchKey("cd /b && make test", "/x") {
		t.Error("different cd targets must not match")
	}
	if MatchKey("cd /a && make test", "/x") != MatchKey("make test", "/a") {
		t.Error("cd /a then X equals X run in /a")
	}
	if MatchKey("cd sub && make test", "/a") != MatchKey("make test", "/a/sub") {
		t.Error("a relative cd resolves against cwd")
	}
}

func TestMatchKeyQuotedCd(t *testing.T) {
	a := MatchKey(`cd "/my dir" && go test ./x`, "/")
	b := MatchKey(`cd "/my dir" && ls -la foo`, "/")
	if a == b {
		t.Error("a quoted cd target must be stripped, not tokenised")
	}
	if a != MatchKey("go test ./x", "/my dir") {
		t.Error("quoted cd target should become the directory")
	}
}

func TestMatchKeyDropsCredentialValues(t *testing.T) {
	if MatchKey("mysql -p hunter2", "/") != MatchKey("mysql -p other", "/") {
		t.Error("the value after -p must not enter the key")
	}
}

// A run of repeated failures that goes quiet past Window is closed as
// a repeated failure, and a later failure starts a new run.
func TestRepeatedRunExpires(t *testing.T) {
	w := int(Window / time.Minute)
	got := Distill([]Event{
		ev(0, "make build", true, "syntax error"),
		ev(1, "make build", true, "syntax error"),
		ev(w+10, "make build", true, "syntax error"),
		ev(w+11, "make build", false, ""),
	})
	if len(got) != 2 || got[0].Rule != RuleRepeatedFailure || got[1].Rule != RuleErrorThenFix {
		t.Fatalf("want repeated then error-then-fix, got %+v", got)
	}
}

// explained() must agree with filters.IsExplained; distill keeps its
// own copy only to stay import-free.
func TestExplainedAgreesWithFilters(t *testing.T) {
	for _, c := range []string{
		filters.ErrClassCommandNotFound, filters.ErrClassNoSuchFile, filters.ErrClassPermissionDenied,
		filters.ErrClassSyntax, filters.ErrClassUsage, filters.ErrClassNetwork,
		filters.ErrClassTimeout, filters.ErrClassTestFailure, "exit 1", "exit 127", "",
	} {
		if explained(c) != filters.IsExplained(c) {
			t.Errorf("explained(%q) disagrees with filters.IsExplained", c)
		}
	}
}
