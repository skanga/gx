package main

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestGithubDraftCommands(t *testing.T) {
	repo, home, bin := t.TempDir(), t.TempDir(), t.TempDir()
	capture := filepath.Join(t.TempDir(), "prompt")
	t.Setenv("GX_TEST_CAPTURE_PROMPT", capture)
	const draft = "# **Fix startup**\n\n## Summary\nPreserve the user's draft."
	run := func(code int, reply string, args ...string) string {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+home, "GX_PROVIDER=chat", "GX_BASE_URL=http://fixture", "GX_MODEL=fixture", "GX_TEST_FINAL_REPLY="+reply, "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		var out, diag bytes.Buffer
		cmd.Stdout = &out
		cmd.Stderr = &diag
		_ = cmd.Run()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code {
			t.Fatalf("%v stdout=%s stderr=%s", args, &out, &diag)
		}
		if code != 0 {
			return diag.String()
		}
		return out.String()
	}
	if runtime.GOOS != "windows" {
		if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\nprintf '%s\\n' \"$@\" > args\ncat > body\necho github-fixture-url\n"), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if msg := run(1, draft, "pr"); !strings.Contains(msg, "git repository") {
		t.Fatal(msg)
	}
	if msg := run(0, draft, "issue", "context", "--create"); msg != draft {
		t.Fatal(msg)
	}
	data, err := os.ReadFile(capture)
	if err != nil || !strings.Contains(string(data), "Additional context: context --create") || !strings.Contains(string(data), "## Steps to Reproduce") {
		t.Fatal(string(data), err)
	}
	if msg := run(2, draft, "issue", "--unknown"); !strings.Contains(msg, "unknown") {
		t.Fatal(msg)
	}
	if _, err := exec.Command("git", "init", "-q", repo).CombinedOutput(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("from fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", repo, "add", "sample.txt").CombinedOutput(); err != nil {
		t.Fatal(string(out), err)
	}
	if msg := run(0, draft, "pr", "--model", "fixture", "--", "--create"); msg != draft {
		t.Fatal(msg)
	}
	data, err = os.ReadFile(capture)
	if err != nil || !strings.Contains(string(data), "Staged diff stat:\nsample.txt") || !strings.Contains(string(data), "Additional context: --create") || !strings.Contains(string(data), "## Testing") {
		t.Fatal(string(data), err)
	}
	if msg := run(1, "Only a title", "issue", "--create"); !strings.Contains(msg, "title/body") {
		t.Fatal(msg)
	}
	if runtime.GOOS == "windows" {
		return
	}
	if _, err := os.Stat(filepath.Join(repo, "args")); !os.IsNotExist(err) {
		t.Fatal("unexpected publication before --create", err)
	}
	t.Setenv("GX_TEST_DRAFT_TOOL", "1")
	t.Setenv("GX_MODE", "full-access")
	for _, name := range []string{"pr", "issue"} {
		if msg := run(0, draft, name, "--create", "please review"); msg != "github-fixture-url\n" {
			t.Fatal(msg)
		}
		got, _ := os.ReadFile(filepath.Join(repo, "args"))
		body, _ := os.ReadFile(filepath.Join(repo, "body"))
		if string(got) != name+"\ncreate\n--title\nFix startup\n--body-file\n-\n" || string(body) != "## Summary\nPreserve the user's draft." {
			t.Fatal(string(got), string(body))
		}
	}
}
