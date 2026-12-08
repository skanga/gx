package workspace

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gx/internal/model"
)

func TestShellProfileInvocation(t *testing.T) {
	for _, tc := range []struct {
		path, profile string
		tty           bool
		want          []string
	}{
		{"/bin/bash", "clean", false, []string{"--noprofile", "--norc", "-c", "pwd"}},
		{"/bin/bash", "user", false, []string{"--login", "-O", "expand_aliases", "-c", "pwd"}},
		{"/bin/bash", "user", true, []string{"--login", "-i", "-c", "pwd"}},
		{"/bin/zsh", "clean", true, []string{"-f", "-i", "-c", "pwd"}},
		{"/bin/zsh", "user", false, []string{"-l", "-i", "-c", `(( ${+functions[builtin]} )) && \unfunction builtin; \builtin unsetopt equals; \builtin trap - TERM; pwd`}},
	} {
		r := ShellRun{ShellPath: tc.path, Profile: tc.profile, TTY: tc.tty, Command: "pwd"}
		if got := r.profileArgs(); !slices.Equal(got, tc.want) {
			t.Errorf("%s %s tty=%t: %q", tc.path, tc.profile, tc.tty, got)
		}
	}
}

func TestShellProfileExecution(t *testing.T) {
	if !supportsShellProfiles {
		t.Skip("requires native shell profiles")
	}
	ctx := context.Background()
	w := testWorkspace(t)
	defer w.CloseShellJobs()
	explicit := filepath.Join(t.TempDir(), "bash")
	if err := os.WriteFile(explicit, []byte("#!/bin/sh\nprintf '%s ' \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args       map[string]any
		wantOutput string
	}{
		{map[string]any{"command": "pwd", "profile": "clean"}, w.Root},
		{map[string]any{"command": "pwd", "tty": true, "shell": map[string]any{"kind": "executable", "path": explicit, "clean_start": true}}, "--noprofile --norc -i -c pwd"},
	} {
		raw, _ := json.Marshal(tc.args)
		a, err := w.Prepare(ctx, model.Call{Name: "shell", Arguments: string(raw)})
		if err != nil {
			t.Fatal(err)
		}
		id, _, ok := a.PermissionCommand()
		path := a.CommandExecutable()
		if !ok || a.Routine || !strings.Contains(id, fmt.Sprintf("@fx-terminal-env:clean:%d:%s::pwd", len(path), path)) {
			t.Fatalf("profile was not bound: %s", id)
		}
		out, err := a.Execute(ctx)
		var result struct {
			Output string `json:"output_delta"`
			Code   *int   `json:"exit_code"`
		}
		if err != nil || json.Unmarshal([]byte(out), &result) != nil || result.Code == nil || *result.Code != 0 || !strings.Contains(result.Output, tc.wantOutput) {
			t.Fatal(out, err)
		}
	}
}

func TestShellProfileValidation(t *testing.T) {
	for _, args := range []string{
		`{"command":"pwd","profile":"system"}`,
		`{"command":"pwd","tty":true,"shell":{"kind":"executable","path":"bash"}}`,
		`{"command":"pwd","tty":true,"shell":{"kind":"executable","path":"/bin/sh"}}`,
		`{"command":"pwd","tty":true,"shell":{"kind":"executable","path":"/bin/bash","extra":true}}`,
		`{"command":"pwd","tty":true,"shell":{"kind":"executable","path":"/bin/bash","clean_start":"no"}}`,
		`{"command":"pwd","tty":true,"profile":"clean","shell":{"kind":"executable","path":"/bin/bash"}}`,
	} {
		if _, err := ParseShellRun(args); err == nil {
			t.Errorf("accepted %s", args)
		}
	}
}

func TestCapturedLoginShellElision(t *testing.T) {
	if !supportsShellProfiles {
		t.Skip("requires a native login shell")
	}
	login, err := accountShell(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !supportedProfileShell(login) {
		t.Skip("the account uses a fallback shell")
	}
	for _, tc := range []struct {
		profile      string
		clean, valid bool
	}{
		{"clean", true, true}, {"user", false, true}, {"user", true, false},
	} {
		raw, _ := json.Marshal(map[string]any{"command": "pwd", "profile": tc.profile,
			"shell": map[string]any{"kind": "executable", "path": login, "clean_start": tc.clean}})
		run, err := ParseShellRun(string(raw))
		if (err == nil) != tc.valid || tc.valid && (run.Profile != tc.profile || run.ShellPath != login) {
			t.Fatalf("%s: %+v, %v", raw, run, err)
		}
	}
}
