package profile

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestExperimentalWorkspaceOverrides(t *testing.T) {
	storage, repo := t.TempDir(), t.TempDir()
	subdir := filepath.Join(repo, "subdir")
	if err := os.Mkdir(subdir, 0700); err != nil {
		t.Fatal(err)
	}
	doc := map[string]any{"experimental": map[string]bool{"hooks": false, "sandbox_execution": true}, "workspaces": map[string]any{repo: map[string]any{"experimental": map[string]bool{"hooks": true, "sandbox_execution": false}}}}
	raw, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(storage, SettingsFile), raw, 0600); err != nil {
		t.Fatal(err)
	}
	for _, workspace := range []string{repo, subdir} {
		hooks, err := (HookActivation{}).Enabled(storage, workspace)
		if err != nil || hooks != (workspace == repo) {
			t.Fatal(workspace, hooks, err)
		}
		sandbox, err := ExperimentalEnabled(storage, workspace, SandboxExecution)
		if err != nil || sandbox != (workspace == subdir) {
			t.Fatal(workspace, sandbox, err)
		}
	}
}
