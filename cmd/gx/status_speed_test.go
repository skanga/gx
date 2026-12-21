package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gx/internal/testutil"
)

func TestStatusUltrafastRequest(t *testing.T) {
	repo, home := testutil.Workspace(t), t.TempDir()
	for _, dir := range []string{".git", ".gx"} {
		if err := os.Mkdir(filepath.Join(repo, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	run := func(raw string, present, want bool, flags ...string) {
		t.Helper()
		args := append([]string{"-test.run=^TestAskProcess$", "--"}, flags...)
		cmd := exec.Command(os.Args[0], append(args, "status", "--json")...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_HOME="+home, "GX_ASK_CHILD=1", "GX_MODEL=fixture", "GX_PROVIDER=chat")
		cmd.Env = slices.DeleteFunc(cmd.Env, func(s string) bool { return strings.HasPrefix(s, "GX_ULTRAFAST=") })
		if present {
			cmd.Env = append(cmd.Env, "GX_ULTRAFAST="+raw)
		}
		var stderr bytes.Buffer
		cmd.Stderr = &stderr
		out, err := cmd.Output()
		if err != nil {
			t.Fatal(err, stderr.String())
		}
		var r struct {
			Ultra    *bool `json:"ultrafast_requested"`
			Commands []struct{ Name, Description string }
		}
		if err := json.Unmarshal(out, &r); err != nil || r.Ultra == nil || *r.Ultra != want {
			t.Fatalf("ultrafast=%s: %s %v", raw, out, err)
		}
		if len(r.Commands) != 1 || r.Commands[0].Name != "compact" || r.Commands[0].Description == "" {
			t.Fatal(r.Commands)
		}
		if raw == "invalid" && !strings.Contains(stderr.String(), "GX_ULTRAFAST must be a boolean") {
			t.Fatal(stderr.String())
		}
	}
	run("", false, false)
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(`{"ultrafast_mode":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	run("", false, true)
	run("invalid", true, true)
	raw, err := json.Marshal(map[string]any{"ultrafast_mode": true, "workspaces": map[string]any{repo: map[string]bool{"ultrafast_mode": false}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "settings.json"), raw, 0600); err != nil {
		t.Fatal(err)
	}
	run("", false, false)
	run(" YES ", true, true)
	run("off", true, false)
	run("yes", true, false, "--no-ultrafast")
}
