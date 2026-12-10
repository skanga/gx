package profile

import (
	"encoding/json"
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

func TestModelAndEffortChoice(t *testing.T) {
	root := t.TempDir()
	if err := SaveModelWithEffort(root, "codex", "one", "high"); err != nil {
		t.Fatal(err)
	}
	check := func(wantModel, wantEffort string) {
		t.Helper()
		got, err := Model(root, "codex")
		if err != nil || got != wantModel {
			t.Fatal(got, err)
		}
		raw, err := SettingsJSON(root)
		var doc struct{ Effort string }
		if err != nil || json.Unmarshal(raw, &doc) != nil || doc.Effort != wantEffort {
			t.Fatal(string(raw), err)
		}
	}
	if err := SaveModelWithEffort(root, "codex", "two", "invalid level"); err == nil {
		t.Fatal("invalid picker choice accepted")
	}
	check("one", "high")
	if err := SaveModel(root, "codex", "two"); err != nil {
		t.Fatal(err)
	}
	check("two", "high")
	if err := SaveModelWithEffort(root, "codex", "two", "default"); err != nil {
		t.Fatal(err)
	}
	check("two", "auto")
}
