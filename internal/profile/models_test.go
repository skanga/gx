package profile

import (
	"os"
	"path/filepath"
	"testing"
)

func TestModelSettingsMigration(t *testing.T) {
	root := t.TempDir()
	put := func(name, raw string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	put(ModelsFile, `{"provider":"chat","grok:one":"gx-old","chat:other":"local-only"}`)
	check := func(connection, want string) {
		t.Helper()
		got, err := Model(root, connection)
		if err != nil || got != want {
			t.Fatalf("%s = %q, %v; want %q", connection, got, err, want)
		}
	}
	check("grok:one", "gx-old")
	check("chat:different", "")
	put(SettingsFile, `{"provider":"GROK","grok_model":"fx-old","codex_model":"gpt","model":"gateway-model","models":{"local":"custom"},"theme":"dark"}`)
	if p, err := SelectedProvider(root); p != "grok" || err != nil {
		t.Fatal(p, err)
	}
	check("grok:one", "fx-old")
	check("codex:one", "gpt")
	check("gateway:one", "gateway-model")
	check("local:x", "custom")
	check("chat:other", "local-only")
	if err := SelectProvider(root, "grok", "grok:one", "grok-new"); err != nil {
		t.Fatal(err)
	}
	fields, err := ReadModelSettings(root)
	if err != nil || fields.Value("grok_model") != "" || fields.Value("models.grok") != "grok-new" || fields.Value("provider") != "grok" {
		t.Fatal(fields, err)
	}
	check("codex:one", "gpt")
	check("local:x", "custom")
	if theme, err := SavedTheme(root); theme != "dark" || err != nil {
		t.Fatal(theme, err)
	}
	put(SettingsFile, `{"models":[]}`)
	if err := SaveModel(root, "grok:one", "new"); err == nil {
		t.Fatal("overwrote malformed model settings")
	}
}
