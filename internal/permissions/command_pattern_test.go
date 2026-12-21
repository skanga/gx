package permissions

import (
	"runtime"
	"strings"
	"testing"

	"gx/internal/profile"
)

func TestCommandRulePrecedence(t *testing.T) {
	root, external := t.TempDir(), t.TempDir()
	rules := profile.PermissionRules{
		{Permission: "bash", Pattern: "*", Action: "deny"},
		{Permission: "run_command", Pattern: "echo *", Action: "ask"},
		{Permission: "bash", Pattern: "echo hi*", Action: "allow"},
		{Permission: "shell", Pattern: "*", Action: "allow"},
	}
	for _, tc := range []struct{ cwd, command, want string }{
		{root, "pwd", "deny"},
		{root, "echo hi", "allow"},
		{root, "echo hi && pwd", "ask"},
		{root, "echo hi > file", "ask"},
		{external, "echo hi", "ask"},
	} {
		if got := CommandRule(rules, root, tc.cwd, tc.command); got.Action != tc.want {
			t.Errorf("%q in %q: got %+v, want %s", tc.command, tc.cwd, got, tc.want)
		}
	}
}

// Port of fx's configured command rules and static command grammar cases.
func TestWildcardCommandSyntax(t *testing.T) {
	for _, tc := range []struct {
		pattern, command string
		want             bool
	}{
		{"git status --?", "git status --x", true},
		{"git * --?", "git status --xy", false},
		{"go test *", "go test ./...", true},
		{"go test *", "go test ./... | cat", false},
		{"go test *", "go test . && pwd", false},
		{"go test *", "go test $pkg", false},
		{"go test *", "go test *", false},
		{"git *", "git status > file", false},
		{"*", "A=B git status", false},
		{"*", " leading", false},
		{"*", "trailing ", false},
		{"*", "two\nlines", false},
		{"echo *", "echo 'literal | text'", runtime.GOOS != "windows"},
		{"echo *", "echo 'unterminated", false},
		{"echo '*'", "echo 'abc'", false},
		{"echo '*'", "echo '*'", runtime.GOOS != "windows"},
		{"echo *", "echo \"text\"", false},
		{"echo \"fixed\"", "echo \"fixed\"", true},
		{"echo ???", "echo abc", true},
		{"echo *x*x?", "echo aaaxxxb", true},
		{"echo *z", "echo " + strings.Repeat("a", 65536), false},
	} {
		if got := commandMatches(tc.pattern, tc.command); got != tc.want {
			t.Errorf("%q matching %.80q: got %t, want %t", tc.pattern, tc.command, got, tc.want)
		}
	}
	for _, line := range []string{"echo '%X%'", "echo %X%", "echo 'a & b'"} {
		if staticCommand(line, false, true) {
			t.Errorf("accepted cmd.exe expression %q", line)
		}
	}
}
