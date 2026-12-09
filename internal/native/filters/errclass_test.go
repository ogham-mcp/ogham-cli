package filters

import "testing"

func TestErrorClass(t *testing.T) {
	cases := []struct {
		name, in, want string
	}{
		{"command not found", "Exit code 127\nzsh: command not found: jqq", ErrClassCommandNotFound},
		{"no such file", "Exit code 1\nls: /nope: No such file or directory", ErrClassNoSuchFile},
		{"permission denied", "Exit code 1\nrm: /etc/hosts: Permission denied", ErrClassPermissionDenied},
		{"syntax", "Exit code 2\nbash: -c: line 1: syntax error near unexpected token `)'", ErrClassSyntax},
		{"usage", "Exit code 1\nError: unknown flag: --frobnicate", ErrClassUsage},
		{"network", "Exit code 6\ncurl: (6) Could not resolve host: example.invalid", ErrClassNetwork},
		{"timeout", "Command timed out after 2m 0s", ErrClassTimeout},
		{"test failure", "Exit code 1\n--- FAIL: TestFoo (0.00s)", ErrClassTestFailure},
		{"timeout flag is usage", "Exit code 1\nError: unknown flag: --timeout", ErrClassUsage},
		{"db does not exist", "Exit code 1\npsql: FATAL: database \"x\" does not exist", "exit 1"},
		{"failed attempts", "Exit code 1\nlogin: 3 failed attempts", "exit 1"},
		{"pytest summary", "Exit code 1\n=== 2 failed, 5 passed in 0.31s ===", ErrClassTestFailure},
		{"bare exit", "Exit code 3\nsomething odd happened", "exit 3"},
		{"empty", "", ""},
		{"no exit line", "mystery", ""},
	}
	for _, c := range cases {
		if got := ErrorClass(c.in); got != c.want {
			t.Errorf("%s: ErrorClass(%q) = %q; want %q", c.name, c.in, got, c.want)
		}
	}
}

// The class is a fixed label, so no byte of stderr can reach memory
// content through it (#26 finding 1). A secret in stderr must not
// survive into the returned value.
func TestErrorClassNeverEchoesInput(t *testing.T) {
	in := "Exit code 1\nauth failed for token ghp_0123456789abcdefghijklmnopqrstuvwxyz"
	got := ErrorClass(in)
	if got != "exit 1" {
		t.Fatalf("ErrorClass = %q; want the bare exit label", got)
	}
}

func TestIsExplained(t *testing.T) {
	for class, want := range map[string]bool{
		ErrClassNoSuchFile: true,
		"exit 1":           false,
		"":                 false,
	} {
		if got := IsExplained(class); got != want {
			t.Errorf("IsExplained(%q) = %v; want %v", class, got, want)
		}
	}
}
