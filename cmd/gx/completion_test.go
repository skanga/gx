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
		{[]string{"config", "get", "models."}, "models.anthropic\nmodels.chat\nmodels.codex\nmodels.copilot\nmodels.gateway\nmodels.google\nmodels.grok\n"},
		{[]string{"config", "set", "models."}, ""},
		{[]string{"config", "get", "provider"}, "provider\nprovider_order\nprovider_strict\nproviders\n"},
		{[]string{"config", "set", "provider"}, "provider_strict\n"},
		{[]string{"config", "unset", "sound."}, "sound.attention_required\nsound.max\nsound.turn_end\n"},
		{[]string{"config", "get", "--global", "context_limits.project"}, "context_limits.project_instruction_file_bytes\ncontext_limits.project_instructions_total_bytes\n"},
		{[]string{"config", "set", "tool_placement.read_file", "t"}, "toolbox\n"},
		{[]string{"config", "set", "theme", "ge"}, "geist\n"},
		{[]string{"config", "set", "session_titles", "f"}, "false\n"},
		{[]string{"config", "set", "exp"}, "experimental.hooks\nexperimental.monitor\nexperimental.sandbox_execution\n"},
		{[]string{"config", "get", "theme", ""}, ""},
		{[]string{"config", "schema", "--"}, "--help\n--project\n"},
		{[]string{"config", "set", "fast_mode", "true", "--"}, "--global\n--help\n--json\n"},
		{[]string{"config", "unset", "--"}, "--global\n--help\n--json\n"},
		{[]string{"--context-limit", "skill_file_bytes=0", "config", "set", "max_"}, "max_agent_steps\nmax_tool_result_bytes\n"},
		{[]string{"--add-dir", "/another", "as"}, "ask\n"},
		{[]string{"--add-dir", "/another", "ask", "--stream"}, "--stream-events\n"},
		{[]string{"--profile", "reader", "session", "re"}, "recover\nresume\n"},
		{[]string{"--instances", "2", "session", "res"}, "resume\n"},
		{[]string{"ask", "--profile"}, ""},
		{[]string{"ask", "--context-limit"}, ""},
		{[]string{"ask", "--tool-placement"}, ""},
		{[]string{"--context-limit", "skill_chunk_bytes=0", "--ver"}, "--version\n"},
		{[]string{"ask", "--instances"}, ""},
		{[]string{"mcp", "add", "--env", "K=V", "sl"}, "slack\n"},
		{[]string{"hook", "ls", "--j"}, "--json\n"},
		{[]string{"slack", "--j"}, "--json\n"},
		{[]string{"hooks", "trust", "--j"}, "--json\n"},
		{[]string{"session", "recover", "--h"}, "--help\n"},
		{[]string{"co"}, "completion\nconfig\n"},
		{[]string{"--provider", "codex", "models", ""}, "ls\n"},
		{[]string{"completion", ""}, "bash\nfish\nzsh\n"},
		{[]string{"ask", "--stream"}, "--stream-events\n"},
		{[]string{"provider", "go"}, "google\n"},
		{[]string{"logout", "google", "--dis"}, "--disconnect\n"},
		{[]string{"login", "google", "--api"}, "--api-key\n"},
		{[]string{"ask", "--provider=co"}, "--provider=codex\n--provider=copilot\n"},
		{[]string{"ask", "--permission-mode", "f"}, "full-access\n"},
		{[]string{"session", "fork", "last", "--j"}, "--json\n"},
		{[]string{"sessions", "ls", "--li"}, "--limit\n--live\n"},
		{[]string{"--", ""}, ""},
		{[]string{"ask", "prompt", "--str"}, "--stream-events\n"},
		{[]string{"pr", "draft context", "--cr"}, "--create\n"},
		{[]string{"issue", "draft context", "--provider", "co"}, "codex\ncopilot\n"},
		{[]string{"ask", "--", "prompt", "--str"}, ""},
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

func TestBashCompletionWordBreaks(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("requires bash")
	}
	dir := t.TempDir()
	shim := "#!/bin/sh\nexec \"$GX_TEST_BINARY\" -test.run=^TestAskProcess$ -- \"$@\"\n"
	if err := os.WriteFile(filepath.Join(dir, "gx"), []byte(shim), 0700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bash, "-c", `set -eu
adapter=$(gx completion bash)
eval "$adapter"
PATH=/gx-completion-test-empty-path
check() {
    local expected="$1"
    shift
    COMP_WORDS=(gx "$@")
    COMP_CWORD=$((${#COMP_WORDS[@]} - 1))
    _gx_complete
    [[ "${COMPREPLY[*]-}" == "$expected" ]] || { echo "got '${COMPREPLY[*]-}' for $*, expected '$expected'"; exit 1; }
}
check 'list get set unset schema' config ''
check --project config schema --p
check status_line.context config get status_line.c
check '$schema' config get '$sc'
check '' config get theme ''
check 'ask auto full-access' ask --permission-mode ''
check --permission-mode --model gpt-5 ask --permission-m
check 'list show add remove login logout approve reject call' mcp ''
check 'ls convert' sessions ''
check --global mcp add --g
check 'today 7d month' usage --period ''
check 'vercel google codex grok copilot anthropic' login ''
check 'bash zsh fish' completion ''
check last -r ''
check '' ask -- prompt --st
check --stream-events ask 'quoted "prompt" *' --str
check true config set session_titles t
check 'codex copilot' ask --provider = co
check '--provider=codex --provider=copilot' ask --provider=co
check slack mcp add --env K = V sl
check --stream-events --add-dir '/two words' ask --str
`)
	cmd.Env = append(os.Environ(), "GX_HOME="+dir, "GX_TEST_BINARY="+os.Args[0],
		"GX_ASK_CHILD=1", "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	if raw, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
}

func TestStandaloneCompletionShells(t *testing.T) {
	for _, shell := range []string{"zsh", "fish"} {
		t.Run(shell, func(t *testing.T) {
			exe, err := exec.LookPath(shell)
			if err != nil {
				t.Skipf("%s unavailable", shell)
			}
			dir := t.TempDir()
			generate := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "completion", shell)
			generate.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+dir)
			raw, err := generate.Output()
			if err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, "completion")
			var harness string
			if shell == "fish" {
				harness = `
set -gx PATH /gx-completion-test-empty-path
_gx_words config get '$sc'
_gx_words ask --provider=co
_gx_words --add-dir '/two words' ask --str
`
			} else {
				raw = append([]byte("compdef() { :; }\n"), raw...)
				harness = `
PATH=/gx-completion-test-empty-path
compadd() { shift; printf '%s\n' "$@"; }
_files() { :; }
check() { words=(gx "$@"); CURRENT=${#words}; PREFIX=${words[CURRENT]}; _gx_complete; }
check config get '$sc'
check ask --provider=co
check --add-dir '/two words' ask --str
`
			}
			if err := os.WriteFile(path, append(raw, harness...), 0600); err != nil {
				t.Fatal(err)
			}
			flag := "-f"
			if shell == "fish" {
				flag = "--no-config"
			}
			out, err := exec.Command(exe, flag, path).CombinedOutput()
			if err != nil || string(out) != "$schema\n--provider=codex\n--provider=copilot\n--stream-events\n" {
				t.Fatalf("%s: %v", out, err)
			}
		})
	}
}

func TestModCommandVisibility(t *testing.T) {
	home := t.TempDir()
	run := func(code int, args ...string) string {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+home)
		out, err := cmd.CombinedOutput()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code {
			t.Fatalf("%q: %v %s", args, err, out)
		}
		return string(out)
	}
	for _, word := range []string{"mod", "mods"} {
		if got := run(2, word, "list"); got != "gx: put the prompt in quotes: gx \""+word+" list\"\n" {
			t.Fatal(got)
		}
	}
	if got := run(2, "modles"); !strings.Contains(got, "did you mean models?") {
		t.Fatal(got)
	}
	for _, enabled := range []bool{false, true} {
		if enabled {
			if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(`{"experimental":{"mods":true}}`), 0600); err != nil {
				t.Fatal(err)
			}
			run(0, "mod", "list")
			run(0, "mods", "list")
			if got := run(0, "mods", "--help"); got != modGuide+"\n" {
				t.Fatal(got)
			}
		}
		for _, args := range [][]string{{"help"}, {"help", "mod"}, {"completion", "--words", "mod"}, {"completion", "bash"}, {"completion", "zsh"}, {"completion", "fish"}} {
			out := run(0, args...)
			visible := strings.Contains(out, "flags:mod add")
			if len(args) > 1 && args[1] == "--words" {
				want := "models\n"
				if enabled {
					want = "mod\n" + want
				}
				if out != want {
					t.Fatalf("got %q, want %q", out, want)
				}
				continue
			}
			if args[0] == "help" {
				visible = strings.Contains(out, "  mod ") || strings.Contains(out, "gx mod ")
			}
			if visible != enabled {
				t.Fatalf("%q: visible=%t, enabled=%t", args, visible, enabled)
			}
		}
	}
}
