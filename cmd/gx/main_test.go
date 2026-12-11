package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// CLI fixtures discover skills and credentials under the user's home directory.
// A child running the CLI inherits its parent's fixture home or an explicit override.
func TestMain(m *testing.M) {
	if os.Getenv("GX_ASK_CHILD") == "1" {
		os.Exit(m.Run())
	}
	home, err := os.MkdirTemp("", "gx-cli-home-")
	if err != nil {
		panic(err)
	}
	for _, key := range []string{"HOME", "USERPROFILE"} {
		if err := os.Setenv(key, home); err != nil {
			panic(err)
		}
	}
	code := m.Run()
	os.RemoveAll(home)
	os.Exit(code)
}

func TestRepositoryRoot(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "nested", "package")
	if err := os.MkdirAll(sub, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".git"), []byte("gitdir: elsewhere"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := repositoryRoot(sub); got != root {
		t.Fatalf("workspace %q, want %q", got, root)
	}
}

func TestHelpOutput(t *testing.T) {
	var guide string
	for _, args := range [][]string{{"help"}, {"-h"}, {"--help"}, {"--provider", "chat", "--help"}, {"ask", "--help"}, {"ask", "--bad", "-h"}, {"ask", "--config", "--help"}, {"ask", "--", "--help"}, {"--resume", "--help"}, {"workspace", "add", "--", "--help"}, {"usage", "--period", "today", "-h"}, {"login", "--bad", "-h"}, {"logout", "--", "--help"}, {"--unknown-option"}} {
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+t.TempDir())
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if args[0] == "--unknown-option" {
			if err == nil || len(out) != 0 || !strings.Contains(stderr.String(), "unknown flag") {
				t.Fatalf("%v: %v stdout=%q stderr=%q", args, err, out, stderr.String())
			}
			continue
		}
		if err != nil || stderr.Len() != 0 {
			t.Fatalf("%v: %v stderr=%s", args, err, &stderr)
		}
		switch args[0] {
		case "ask":
			if !bytes.Contains(out, []byte("--stream-events")) || bytes.Contains(out, []byte(rootGuide)) {
				t.Fatalf("unexpected ask help: %s", out)
			}
		case "login", "logout":
			if !bytes.Contains(out, []byte("ChatGPT subscription")) || !bytes.Contains(out, []byte("gx "+args[0]+" [vercel|google|codex|grok]")) {
				t.Fatalf("unexpected sign-in help: %s", out)
			}
		case "workspace":
			if string(out) != workspaceHelp+"\n" {
				t.Fatalf("unexpected workspace help: %s", out)
			}
		case "usage":
			if string(out) != usageHelp+"\n" {
				t.Fatalf("unexpected usage help: %s", out)
			}
		case "--resume":
			if string(out) != resumeHelp+"\n" {
				t.Fatalf("unexpected resume help: %s", out)
			}
		default:
			if guide == "" {
				guide = string(out)
			}
			if string(out) != guide || !strings.Contains(guide, "session fork") || !strings.Contains(guide, "--provider") || !strings.Contains(guide, "Examples:") {
				t.Fatalf("unexpected root help for %v: %s", args, out)
			}
		}
	}
}

func TestProfileHomeBeforeDispatch(t *testing.T) {
	home := t.TempDir()
	file := filepath.Join(home, "file")
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	nested := filepath.Join(home, "new", "parent", "profile")
	for _, tc := range []struct{ profile, reason string }{
		{"relative", "must be an absolute path"},
		{filepath.VolumeName(home) + string(os.PathSeparator), "can't be the root folder"},
		{home + string(os.PathSeparator), "can't be your home folder"},
		{file, "must name a folder"},
		{filepath.Join(file, "profile"), "must name a folder"},
		{nested, ""},
	} {
		cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "--version")
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "HOME="+home, "USERPROFILE="+home, "GX_HOME="+tc.profile)
		var out, diag bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &diag
		err := cmd.Run()
		if tc.reason == "" {
			if err != nil || out.Len() == 0 || diag.Len() != 0 {
				t.Fatal(err, out.String(), diag.String())
			}
		} else if err == nil || cmd.ProcessState.ExitCode() != 1 || out.Len() != 0 || !strings.Contains(diag.String(), "GX_HOME "+tc.reason) {
			t.Errorf("%q: %v %s%s", tc.profile, err, out.String(), diag.String())
		}
	}
	if info, err := os.Stat(filepath.Dir(nested)); err != nil || !info.IsDir() {
		t.Fatal(info, err)
	}
	if _, err := os.Stat(nested); !os.IsNotExist(err) {
		t.Fatalf("version created a profile: %v", err)
	}
}

func TestGlobalLaunchOverrides(t *testing.T) {
	for _, tc := range []struct {
		args   []string
		code   int
		prefix string
	}{
		{[]string{"--context-limit"}, 2, "gx: --context-limit needs a value"},
		{[]string{"--context-limit", "unknown=1", "ask", "--help"}, 2, "gx: invalid global launch option: UnknownContextLimit"},
		{[]string{"session", "resume", "last", "--context-limit=skill_chunk_bytes="}, 2, "gx: invalid global launch option: InvalidContextLimitOverride"},
		{[]string{"--context-limit", "skill_chunk_bytes=-1", "--version"}, 2, "gx: invalid global launch option: InvalidContextLimitValue"},
		{[]string{"ask", "hello", "--context-limit=skill_chunk_bytes=1"}, 2, "gx ask: unknown flag --context-limit; it goes before the command: gx --context-limit <spec> ask"},
		{[]string{"ask", "--tool-placement", "shell=direct"}, 2, "gx ask: unknown flag --tool-placement; it goes before the command: gx --tool-placement <spec> ask"},
		{[]string{"--tool-placement=shell=bad", "config", "schema"}, 2, "gx: --tool-placement puts a tool in toolbox or direct"},
		{[]string{"--context-limit", "skill_chunk_bytes=1_024", "--tool-placement=shell=direct", "-v"}, 0, buildVersion()},
		{[]string{"--fast", "--version"}, 2, "gx: agent-run flags such as --fast"},
	} {
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, tc.args...)...)
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+t.TempDir())
		out, _ := cmd.CombinedOutput()
		if cmd.ProcessState.ExitCode() != tc.code || !strings.HasPrefix(string(out), tc.prefix) {
			t.Errorf("%q: exit %d, output %q", tc.args, cmd.ProcessState.ExitCode(), out)
		}
	}
}
