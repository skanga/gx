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
