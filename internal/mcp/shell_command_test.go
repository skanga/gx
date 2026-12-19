package mcp

import (
	"context"
	"strings"
	"testing"
)

func TestShellCommandUsage(t *testing.T) {
	var r Runtime
	defer r.Close()
	storage, cwd := t.TempDir(), t.TempDir()
	for _, tc := range []struct {
		line, want string
		valid      bool
	}{
		{"list --json", "/mcp list: unknown flag --json\nusage: /mcp list", false},
		{"show fixture --json", "/mcp show: unknown flag --json\nusage: /mcp show NAME", false},
		{"list --json --help", "usage: /mcp list", true},
		{"show -h", "usage: /mcp show NAME", true},
		{"approve --al", "/mcp approve: unknown flag --al (did you mean --all?)\nusage: /mcp approve NAME | --all", false},
		{"approve -h", "usage: /mcp approve NAME | --all", true},
		{"reject -h", "usage: /mcp reject NAME", true},
		{"auth x", "/mcp auth is now /mcp login NAME.", false},
		{"reload", "/mcp reload is gone: gx loads MCP config changes at your next prompt or /mcp command.", false},
		{"add x --", "/mcp add needs a command after --.\n" + commandUsage("add", true), false},
		{"call list example", "/mcp call runs only in a command that gx's shell tool runs: gx mcp call TOOL [JSON].", false},
	} {
		var out strings.Builder
		err := r.ShellCommand(context.Background(), storage, cwd, strings.Fields(tc.line), &out, &out)
		if err != nil {
			out.WriteString(err.Error())
		}
		if (err == nil) != tc.valid || strings.TrimSpace(out.String()) != tc.want {
			t.Errorf("%q: %q", tc.line, out.String())
		}
	}
}
