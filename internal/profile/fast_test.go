package profile

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFastPreferenceBindingAndWorkspace(t *testing.T) {
	root := t.TempDir()
	repo := "/repo"
	check := func(want bool, id string) {
		t.Helper()
		got, binding, err := FastDefault(root, repo, "codex")
		if err != nil || got != want || binding != FastBinding("codex", id) {
			t.Fatalf("FastDefault = %t %q %v, want %t bound to %q", got, binding, err, want, id)
		}
	}
	if err := os.WriteFile(filepath.Join(root, SettingsFile), []byte(`{"models":{"codex":"a"},"fast_mode":true,"fast_mode_model_bound":true,"workspaces":{"/repo":{"fast_mode":true}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	check(true, "")
	on := true
	if err := SaveModelSelection(root, "codex", "b", "high", &on); err != nil {
		t.Fatal(err)
	}
	check(true, "b")
	if err := SaveModel(root, "codex", "c"); err != nil {
		t.Fatal(err)
	}
	check(true, "")
	if _, err := SaveAgentSwitch(root, "fast_mode", nil); err != nil {
		t.Fatal(err)
	}
	check(false, "")
}

func TestLegacyFastBindingMigration(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, FastSetting)
	binding := FastBinding("codex", "a")
	if err := os.WriteFile(path, []byte("true "+binding), 0600); err != nil {
		t.Fatal(err)
	}
	if on, got, err := FastDefault(root, "", "codex"); err != nil || !on || got != binding {
		t.Fatalf("legacy = %v %q %v", on, got, err)
	}
	on := true
	if _, err := SaveAgentSwitch(root, "fast_mode", &on); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("legacy file after save: %v", err)
	}
	if enabled, got, err := FastDefault(root, "", "codex"); err != nil || !enabled || got != "" {
		t.Fatalf("migrated = %v %q %v", enabled, got, err)
	}
}
