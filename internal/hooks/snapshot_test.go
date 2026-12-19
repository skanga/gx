package hooks

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"gx/internal/profile"
)

func TestDispatchKeepsSelectedCommandsWhenSourceChanges(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses POSIX cp and shell redirection")
	}
	for _, test := range []struct {
		name             string
		sample, agent    bool
		decision, marker string
	}{
		{"person test", true, false, "proceed", "old\n"},
		{"agent test", true, true, "deny", ""},
		{"live event", false, false, "deny", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Setenv("AI_AGENT", "")
			parent := t.TempDir()
			root, repo := filepath.Join(parent, "profile"), filepath.Join(parent, "repo")
			for _, d := range []string{root, repo} {
				if err := os.Mkdir(d, 0700); err != nil {
					t.Fatal(err)
				}
			}
			write := func(path string, data []byte) {
				t.Helper()
				if err := os.WriteFile(path, data, 0600); err != nil {
					t.Fatal(err)
				}
			}
			config := func(label string) []byte {
				h := []map[string]string{
					{"id": "first", "type": "command", "command": "cp next.json ../profile/hooks.json && cp next-trust.json ../profile/hooks-trust.json"},
					{"id": "second", "type": "command", "command": "echo " + label + " >> marker"},
				}
				data, err := json.Marshal(map[string]any{"hooks": map[string]any{"PreToolUse": []any{map[string]any{"hooks": h}}}})
				if err != nil {
					t.Fatal(err)
				}
				return data
			}
			write(filepath.Join(root, "settings.json"), []byte(`{"experimental":{"hooks":true}}`))
			approve := func(label string) {
				t.Helper()
				write(filepath.Join(root, "hooks.json"), config(label))
				if _, err := profile.ChangeHookTrust(context.Background(), root, repo, true); err != nil {
					t.Fatal(err)
				}
			}
			approve("new")
			nextTrust, err := os.ReadFile(filepath.Join(root, profile.HooksTrustFile))
			if err != nil {
				t.Fatal(err)
			}
			write(filepath.Join(repo, "next-trust.json"), nextTrust)
			write(filepath.Join(repo, "next.json"), config("new"))
			approve("old")
			if test.agent {
				t.Setenv("AI_AGENT", "gx")
			}
			result, err := Dispatch(context.Background(), root, repo, Event{Name: "PreToolUse", Match: "shell"}, test.sample)
			if err != nil || result.Decision != test.decision {
				t.Fatal(result, err)
			}
			marker, err := os.ReadFile(filepath.Join(repo, "marker"))
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			if string(marker) != test.marker {
				t.Fatalf("command output %q; want %q", marker, test.marker)
			}
			if test.decision == "deny" && (result.Ran != 1 || len(result.Notices) != 1 || result.Notices[0].Kind != "changed") {
				t.Fatal(result)
			}
			result, err = Dispatch(context.Background(), root, repo, Event{Name: "PreToolUse", Match: "shell"}, test.sample)
			if err != nil || result.Decision != "proceed" || result.Ran != 2 {
				t.Fatal(result, err)
			}
			marker, err = os.ReadFile(filepath.Join(repo, "marker"))
			if err != nil || string(marker) != test.marker+"new\n" {
				t.Fatal(string(marker), err)
			}
		})
	}
}
