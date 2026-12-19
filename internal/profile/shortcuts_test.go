package profile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestShortcutReloadKeepsCompleteLastGoodMap(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, SettingsFile)
	write := func(data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var b ShortcutBindings
	write(`{"shortcuts":{"alt+m":"/model"}}`)
	if notice := b.Reload(dir, true); notice != "" || b.Keys["alt+m"] != "/model" {
		t.Fatalf("initial bindings %v, notice %q", b.Keys, notice)
	}
	for _, data := range []string{"{", "[]", "null", strings.Repeat(" ", maxSettingsBytes+1), `{"shortcuts":null}`, `{"shortcuts":{},"shortcuts":{}}`} {
		write(data)
		if got := b.Reload(dir, false); got != "profile shortcuts could not be read; your previous shortcuts stay active" {
			t.Fatalf("profile of length %d: %q", len(data), got)
		}
		if got := b.Reload(dir, false); got != "" || b.Keys["alt+m"] != "/model" {
			t.Fatalf("unchanged profile: %v, %q", b.Keys, got)
		}
	}
	write(`{"shortcuts":{"zzz":"/help","aaa":"/model"}}`)
	if got := b.Reload(dir, false); got != `profile shortcut "zzz" is invalid; your previous shortcuts stay active` {
		t.Fatalf("first chord in file order: %q", got)
	}
	write(`{"ignored":1e9999,"skill_match_fuzzy":true,"shortcuts":{"f8":"/help"}}`)
	if got := b.Reload(dir, false); got != "" || len(b.Keys) != 1 || b.Keys["f8"] != "/help" {
		t.Fatalf("corrected bindings %v, notice %q", b.Keys, got)
	}
}

func TestShortcutProviderCase(t *testing.T) {
	root := t.TempDir()
	preset := map[string]any{"provider": "CoDeX", "model": "fixture", "effort": "high", "fast_mode": false}
	if _, err := SetShortcut(root, "ctrl+2", preset); err != nil {
		t.Fatal(err)
	}
	keys, err := Shortcuts(root)
	if err != nil {
		t.Fatal(err)
	}
	if keys["ctrl+2"].(map[string]any)["provider"] != "CoDeX" {
		t.Fatal("saved provider spelling changed")
	}
	var b ShortcutBindings
	if notice := b.Reload(root, true); notice != "" {
		t.Fatal(notice)
	}
	if b.Keys["ctrl+2"].(map[string]any)["provider"] != "codex" {
		t.Fatal("preset did not resolve the active protocol")
	}
	for _, bad := range []string{"custom", "groK", "codex "} {
		preset["provider"] = bad
		if ValidateShortcut(preset) == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}
