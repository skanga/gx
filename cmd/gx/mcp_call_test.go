package main

import (
	"bytes"
	"os"
	"os/exec"
	"strings"
	"testing"

	"gx/internal/mcpbridge"
)

func TestMCPCallCLI(t *testing.T) {
	home := t.TempDir()
	for _, tc := range []struct {
		args    []string
		stdin   string
		code    int
		message string
	}{
		{nil, "", 2, "gx mcp call needs a TOOL, or list, search, or help."},
		{[]string{"t", "{}", "{}"}, "", 2, "gx mcp call needs a TOOL and at most one JSON argument."},
		{[]string{"list"}, "", 2, "gx mcp call list needs one server NAME."},
		{[]string{"list", "a", "b"}, "", 2, "gx mcp call list needs one server NAME."},
		{[]string{"help", ""}, "", 2, "gx mcp call help needs one TOOL."},
		{[]string{"search", " "}, "", 2, "gx mcp call search needs a QUERY."},
		{[]string{"list", "--bad"}, "", 2, "gx mcp call: unknown flag --bad"},
		{[]string{"t", "--token=secret"}, "", 2, "gx mcp call: unknown flag --token\n"},
		{[]string{"--", "-h"}, "", 2, "gx mcp call takes no command after --."},
		{[]string{"t", "--help"}, "", 0, "usage: gx mcp call TOOL [JSON | -]"},
		{[]string{"--bad", "-h"}, "", 0, "usage: gx mcp call TOOL [JSON | -]"},
		{[]string{"t", "-"}, "[]", 2, "gx mcp call: the arguments must be one JSON object"},
		{[]string{"t", "-"}, strings.Repeat(" ", mcpbridge.MaxArguments+1), 2, "gx mcp call: the arguments on stdin are larger than 1048576 bytes."},
		{[]string{"search", "open", "issues"}, "", 3, "gx mcp call: no running gx shell call to reach."},
		{[]string{"t", "-"}, "{}", 3, "gx mcp call: no running gx shell call to reach."},
	} {
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--", "mcp", "call"}, tc.args...)...)
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+home, "HOME="+t.TempDir(), mcpbridge.Env+"=")
		cmd.Stdin = strings.NewReader(tc.stdin)
		var out, diag bytes.Buffer
		cmd.Stdout, cmd.Stderr = &out, &diag
		_ = cmd.Run()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != tc.code {
			t.Errorf("%q exit %v %s", tc.args, cmd.ProcessState, diag.String())
			continue
		}
		message, other := diag.String(), out.String()
		if tc.code == 0 {
			message, other = other, message
		}
		if other != "" || !strings.HasPrefix(message, tc.message) || tc.code == 0 && !strings.Contains(message, "gx mcp call search QUERY...") {
			t.Errorf("%q unexpected streams %q %q", tc.args, out.String(), diag.String())
		}
	}
}

func TestMCPCommandDiagnostics(t *testing.T) {
	for _, tc := range []struct {
		args, message string
		code          int
	}{
		{"lsit", "did you mean list?\nusage: gx mcp COMMAND", 2},
		{"list --jsno --json", `"error":"unknown flag --jsno (did you mean --json?)"`, 2},
		{"add --projec=secret", "unknown flag --projec (did you mean --project?)\nusage: gx mcp add", 2},
		{"show", "gx mcp show needs one server NAME.\nusage: gx mcp show NAME [--json]", 2},
		{"remove --gloabl", "did you mean --global?", 2},
		{"login --no-browse", "did you mean --no-browser?", 2},
		{"auth x", "gx mcp auth is now gx mcp login NAME.", 2},
		{"show --token=secret --json", `"error":"unknown flag --token"`, 2},
		{"list --connect", "gx mcp list --connect is now gx mcp show NAME.", 2},
		{"approve --all x", "gx mcp approve takes a NAME or --all, not both.", 2},
		{"approve --all", "No project servers are waiting for approval.", 1},
		{"reject --all", "gx mcp reject: unknown flag --all", 2},
		{"logout --json x", "gx mcp logout: unknown flag --json", 2},
	} {
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--", "mcp"}, strings.Fields(tc.args)...)...)
		cmd.Dir = t.TempDir()
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+t.TempDir(), "HOME="+t.TempDir(), "AI_AGENT=")
		output, _ := cmd.CombinedOutput()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != tc.code || !bytes.Contains(output, []byte(tc.message)) || bytes.Contains(output, []byte("secret")) {
			t.Errorf("%s: %v %s", tc.args, cmd.ProcessState, output)
		}
	}
}
