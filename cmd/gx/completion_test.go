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
		{[]string{"config", "get", "provider"}, "provider\nprovider_order\nprovider_strict\n"},
		{[]string{"config", "set", "provider"}, "provider_strict\n"},
		{[]string{"config", "unset", "sound."}, "sound.attention_required\nsound.max\nsound.turn_end\n"},
		{[]string{"config", "get", "--global", "context_limits.project"}, "context_limits.project_instruction_file_bytes\ncontext_limits.project_instructions_total_bytes\n"},
		{[]string{"config", "set", "tool_placement.read_file", "t"}, "toolbox\n"},
		{[]string{"config", "set", "theme", "ge"}, "geist\n"},
		{[]string{"config", "set", "session_titles", "f"}, "false\n"},
		{[]string{"config", "set", "exp"}, "experimental.hooks\nexperimental.monitor\nexperimental.sandbox_execution\n"},
		{[]string{"config", "get", "theme", ""}, ""},
		{[]string{"config", "schema", "--"}, "--help\n--project\n"},
		{[]string{"--context-limit", "skill_file_bytes=0", "config", "set", "max_"}, "max_agent_steps\nmax_tool_result_bytes\n"},
		{[]string{"co"}, "completion\nconfig\n"},
		{[]string{"--provider", "codex", "models", ""}, "ls\n"},
		{[]string{"completion", ""}, "bash\nfish\nzsh\n"},
		{[]string{"ask", "--stream"}, "--stream-events\n"},
		{[]string{"provider", "go"}, "google\n"},
		{[]string{"logout", "google", "--dis"}, "--disconnect\n"},
		{[]string{"login", "google", "--api"}, "--api-key\n"},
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
