package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestSlackCommandArguments(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		exit    int
		message string
	}{
		{nil, 0, "Manage a Slack bot"},
		{[]string{"--json", "status", "--json"}, 0, "status"},
		{[]string{"--json", "--", "status"}, 0, "status"},
		{[]string{"status", "--", "--json"}, 2, "usage: gx slack"},
		{[]string{"--json"}, 2, "invalid arguments"},
		{[]string{"status", "install", "--json"}, 2, "invalid arguments"},
		{[]string{"--jsno", "--json"}, 2, "unknown flag --jsno (did you mean --json?)"},
		{[]string{"--json=no", "--json"}, 2, "--json doesn't take a value"},
	} {
		t.Run(strings.Join(tc.args, "_"), func(t *testing.T) {
			args := append([]string{"-test.run=^TestAskProcess$", "--", "slack"}, tc.args...)
			cmd := exec.Command(os.Args[0], args...)
			cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+filepath.Join(t.TempDir(), "profile"))
			var diag bytes.Buffer
			cmd.Stderr = &diag
			out, err := cmd.Output()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != tc.exit {
				t.Fatalf("unexpected exit: %v, stdout %q, stderr %q", err, out, diag.String())
			}
			if strings.HasPrefix(tc.message, "usage:") {
				if len(out) != 0 || !strings.Contains(diag.String(), tc.message) {
					t.Fatalf("stdout %q, stderr %q", out, diag.String())
				}
				return
			}
			if diag.Len() != 0 {
				t.Fatal(diag.String())
			}
			if len(tc.args) == 0 {
				if !strings.Contains(string(out), tc.message) {
					t.Fatalf("missing help in %q", out)
				}
				return
			}
			var reply struct {
				Kind, Code, Error, Action string
				Installed                 *bool
			}
			if err := json.Unmarshal(out, &reply); err != nil {
				t.Fatal(err)
			}
			if tc.exit == 2 {
				if reply.Kind != "slack" || reply.Code != "InvalidSlackArguments" || reply.Error != tc.message {
					t.Fatal(string(out))
				}
			} else if reply.Action != tc.message || reply.Installed == nil || *reply.Installed {
				t.Fatal(string(out))
			}
		})
	}
}
