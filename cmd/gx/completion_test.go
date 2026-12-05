package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestCompletionCLI(t *testing.T) {
	profile := filepath.Join(t.TempDir(), "profile")
	invoke := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--", "completion"}, args...)...)
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+profile, "GX_PROVIDER=missing")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
		return string(out)
	}
	for _, tc := range []struct {
		words []string
		want  string
	}{
		{[]string{"co"}, "completion\nconfig\n"},
		{[]string{"--provider", "codex", "models", ""}, "ls\n"},
		{[]string{"completion", ""}, "bash\nfish\nzsh\n"},
		{[]string{"ask", "--stream"}, "--stream-events\n"},
		{[]string{"ask", "--provider=co"}, "--provider=codex\n"},
		{[]string{"ask", "--permission-mode", "f"}, "full-access\n"},
		{[]string{"session", "fork", "last", "--j"}, "--json\n"},
		{[]string{"sessions", "ls", "--li"}, "--limit\n--live\n"},
		{[]string{"--", ""}, ""},
		{[]string{"ask", "prompt", "--"}, ""},
	} {
		if got := invoke(append([]string{"--words"}, tc.words...)...); got != tc.want {
			t.Errorf("complete %q: got %q, want %q", tc.words, got, tc.want)
		}
	}
	for shell, registration := range map[string]string{"bash": "complete -o default", "zsh": "compdef _gx_complete gx", "fish": "complete -c gx"} {
		if !strings.Contains(invoke(shell), registration) {
			t.Errorf("missing %s registration", shell)
		}
	}
	if _, err := os.Stat(profile); !os.IsNotExist(err) {
		t.Fatalf("completion touched profile: %v", err)
	}
}
