package filters

import (
	"regexp"
	"strings"
)

// Error classes are the ONLY trace of a failed command's output that
// may leave the hook process. Each is a fixed label chosen from this
// list; ErrorClass never returns text copied from its input except the
// numeric exit code. That is what keeps #26 finding 1 -- tool output
// never reaches memory content, because output is where secrets get
// past masking -- intact for failure capture (TBU-302).
const (
	ErrClassCommandNotFound  = "command not found"
	ErrClassNoSuchFile       = "no such file"
	ErrClassPermissionDenied = "permission denied"
	ErrClassSyntax           = "syntax error"
	ErrClassUsage            = "usage error"
	ErrClassNetwork          = "network error"
	ErrClassTimeout          = "timeout"
	ErrClassTestFailure      = "test failure"
)

// errClassRules is checked in order; the first match wins. Order
// matters where messages overlap: the most specific causes come first,
// so `unknown flag: --timeout` is a usage error, not a timeout. Each
// pattern is kept narrow on purpose -- a wrong label makes noise look
// explained and switches the keep rules on for it.
var errClassRules = []struct {
	class string
	re    *regexp.Regexp
}{
	{ErrClassCommandNotFound, regexp.MustCompile(`(?i)command not found|is not recognized as an internal or external command`)},
	{ErrClassPermissionDenied, regexp.MustCompile(`(?i)permission denied|operation not permitted|\bEACCES\b`)},
	{ErrClassUsage, regexp.MustCompile(`(?im)unknown (?:flag|option|command|shorthand flag)|invalid (?:option|argument)|^usage:`)},
	{ErrClassSyntax, regexp.MustCompile(`(?i)syntax error|parse error|unexpected token|unexpected EOF`)},
	{ErrClassNoSuchFile, regexp.MustCompile(`(?i)no such file or directory|cannot find the path`)},
	{ErrClassNetwork, regexp.MustCompile(`(?i)could not resolve host|connection refused|no route to host|network is unreachable|connection reset`)},
	{ErrClassTimeout, regexp.MustCompile(`(?i)\btimed out\b|deadline exceeded|\bETIMEDOUT\b`)},
	{ErrClassTestFailure, regexp.MustCompile(`(?m)^--- FAIL|^FAIL\b|\b\d+ failed(?:,| in )|AssertionError`)},
}

var exitCodeLine = regexp.MustCompile(`^Exit code (\d+)`)

// ErrorClass labels the `error` field of a Claude Code
// PostToolUseFailure payload ("Exit code N\n<stderr>"). It returns one
// of the ErrClass constants, "exit N" when nothing more specific
// matched, or "" when the input carries neither.
func ErrorClass(errText string) string {
	if errText == "" {
		return ""
	}
	for _, r := range errClassRules {
		if r.re.MatchString(errText) {
			return r.class
		}
	}
	first, _, _ := strings.Cut(errText, "\n")
	if m := exitCodeLine.FindStringSubmatch(first); m != nil {
		return "exit " + m[1]
	}
	return ""
}

// IsExplained reports whether a class says WHY a command failed, as
// opposed to only that it did. A distilled memory needs the why.
func IsExplained(class string) bool {
	return class != "" && !strings.HasPrefix(class, "exit ")
}
