package main

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestProviderSelectionCLI(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	invoke := func(status int, override, endpoint string, args ...string) string {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_MODELS_FIXTURE=1", "GX_HOME="+root, "GX_MODEL=", "GX_PROVIDER="+override, "GX_BASE_URL="+endpoint, "GX_API_KEY=fixture")
		cmd.Dir = repo
		out, _ := cmd.CombinedOutput()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != status {
			t.Fatalf("%v: %s", args, out)
		}
		return strings.TrimSpace(string(out))
	}
	const endpoint = "http://fixture/v1"
	if got := invoke(0, "", endpoint, "config", "get", "provider"); got != "chat" {
		t.Fatal(got)
	}
	invoke(0, "chat", endpoint, "provider", "codex")
	if got := invoke(0, "", endpoint, "ask", "--no-save", "--json", "hello"); !strings.Contains(got, `"model":"test-model"`) {
		t.Fatal(got)
	}
	for _, override := range []string{"chat", "codex"} {
		args := []string{"models", "--json"}
		if override == "codex" {
			args = append([]string{"--provider", "chat"}, args...)
		}
		got := invoke(0, override, endpoint, args...)
		if !strings.Contains(got, "local-model") {
			t.Fatal(got)
		}
	}
	invoke(1, "", "http://fixture/missing", "provider", "chat")
	invoke(2, "", endpoint, "config", "set", "provider", "chat")
	if got := invoke(0, "", endpoint, "config", "get", "provider"); got != "codex" {
		t.Fatal(got)
	}
	if got := invoke(0, "", endpoint, "provider", "codex"); !strings.Contains(got, "already selected") {
		t.Fatal(got)
	}
	invoke(0, "", endpoint, "provider", "chat")
	if got := invoke(0, "", endpoint, "config", "get", "provider"); got != "chat" {
		t.Fatal(got)
	}
}
