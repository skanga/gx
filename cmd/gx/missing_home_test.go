//go:build linux || darwin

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

// Port of fx's missing durable home and read-only no-create scenarios.
func TestMissingProfileHome(t *testing.T) {
	t.Run("unset", func(t *testing.T) { checkUnavailableHome(t, nil) })
	t.Run("relative", func(t *testing.T) { checkUnavailableHome(t, []string{"HOME=relative"}) })
}

func checkUnavailableHome(t *testing.T, env []string) {
	root := t.TempDir()
	// A repository-local file must never be mistaken for user settings.
	path := filepath.Join(root, "settings.json")
	const decoy = `{"permission_mode":"full-access"}`
	if err := os.WriteFile(path, []byte(decoy), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		cmd        string
		exit       int
		kind, code string
	}{
		{"sessions", 1, "sessions", "HomeNotSet"},
		{"sessions convert", 1, "sessions", "HomeNotSet"},
		{"session last", 1, "session", "HomeNotSet"},
		{"session --id missing.valid-id", 1, "session", "HomeNotSet"},
		{"session fork missing", 1, "session", "HomeNotSet"},
		{"config set effort high", 1, "config", "HomeNotSet"},
		{"workspace clear", 1, "workspace", "HomeNotSet"},
		{"workspace list", 0, "workspace", ""},
		{"config list", 0, "config", ""},
		{"status", 0, "status", ""},
		{"permissions", 0, "permissions", ""},
		{"doctor", 1, "doctor", ""},
		{"ask --resume last hello", 1, "", "HomeNotSet"},
		{"ask hello", 1, "", "CredentialStorageUnavailable"},
	} {
		t.Run(tc.cmd, func(t *testing.T) {
			args := append([]string{"-test.run=^TestAskProcess$", "--"}, strings.Fields(tc.cmd)...)
			cmd := exec.Command(os.Args[0], append(args, "--json")...)
			cmd.Dir = root
			cmd.Env = []string{"GX_ASK_CHILD=1", "PATH=" + os.Getenv("PATH"), "GX_DISABLE_KEYCHAIN=1", "GX_AUTO_UPGRADE=0", "TMPDIR=" + t.TempDir()}
			cmd.Env = append(cmd.Env, env...)
			var out, diag bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &diag
			err := cmd.Run()
			if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != tc.exit || diag.Len() != 0 {
				t.Fatalf("%v: %s %s", err, out.String(), diag.String())
			}
			var result struct {
				Kind, Code, Error, Mode string
				Checks                  []struct{ Name, Status, Detail string }
			}
			if err := json.Unmarshal(out.Bytes(), &result); err != nil {
				t.Fatalf("%v: %s", err, out.String())
			}
			if tc.kind == "" {
				result.Code = result.Error
			}
			if result.Kind != tc.kind || result.Code != tc.code {
				t.Fatal(out.String())
			}
			switch tc.cmd {
			case "doctor":
				for _, check := range result.Checks {
					if check.Name == "state" && check.Status == "warn" && strings.Contains(check.Detail, "HomeNotSet") {
						return
					}
				}
				t.Fatal(out.String())
			case "status":
				if !strings.Contains(out.String(), `"hooks":null`) {
					t.Fatal(out.String())
				}
				fallthrough
			case "permissions":
				if result.Mode != "auto" || strings.Contains(out.String(), `"gx_home"`) {
					t.Fatal(out.String())
				}
			}
		})
	}
	files, err := os.ReadDir(root)
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != decoy {
		t.Fatal(string(data), err)
	}
}
