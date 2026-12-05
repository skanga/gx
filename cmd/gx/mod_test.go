package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/profile"
)

func TestModList(t *testing.T) {
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(`{"experimental":{"mods":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(home, "mods")
	target := filepath.Join(root, ".store", "pack-0123456789abcdef")
	if err := os.MkdirAll(target, 0700); err != nil {
		t.Fatal(err)
	}
	for name, contents := range map[string]string{"mod.json": `{"name":"pack","version":"1.2"}`, ".fx-mod-source.json": `{"source":"/source","ref":null,"commit":null,"pinned":false}`} {
		if err := os.WriteFile(filepath.Join(target, name), []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(target, filepath.Join(root, "pack.off")); err != nil {
		t.Skip(err)
	}
	if err := os.Mkdir(filepath.Join(root, "broken"), 0700); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := modCommand(home, []string{"ls", "--json"}, &out); err != nil {
		t.Fatal(err)
	}
	var list profile.ModList
	if err := json.Unmarshal(out.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if list.Count != 2 || list.OverLimit || list.Mods[0].Status != "broken" || list.Mods[0].Error == nil || list.Mods[1].Status != "off" || list.Mods[1].Source == nil || *list.Mods[1].Source != "/source" {
		t.Fatal(out.String())
	}
	out.Reset()
	if err := modCommand(home, nil, &out); err != nil || !strings.Contains(out.String(), "  error: mod entry is not a symbolic link.\n") || !strings.Contains(out.String(), "off     /source") {
		t.Fatal(out.String(), err)
	}
}

func TestModShow(t *testing.T) {
	home := t.TempDir()
	root := filepath.Join(home, "mods")
	folder := "pack-0123456789abcdef"
	dir := filepath.Join(root, ".store", folder)
	files := map[string]string{
		"settings.json":                                         `{"experimental":{"mods":true}}`,
		"mods/.store/" + folder + "/mod.json":                   `{"name":"pack","version":"1","mcp":{"fs":{"command":["bin/fs","${TOKEN}"]},"web":{"type":"http","url":"https://example.test","headers":{"X-Team":"sensitive-value"}}},"providers":{"demo":{"protocol":"openai-responses","base_url":"https://example.test/v1/","auth":{"type":"bearer","env":"API_KEY"}}}}`,
		"mods/.store/" + folder + "/agents/review/profile.json": `{"permission_mode":null}`,
		"mods/.store/" + folder + "/skills/review/SKILL.md":     "review",
	}
	for name, content := range files {
		p := filepath.Join(home, name)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join(".store", folder), filepath.Join(root, "pack")); err != nil {
		t.Skip(err)
	}
	if err := os.Symlink(filepath.Join(dir, "skills", "review"), filepath.Join(dir, "skills", "duplicate")); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := modCommand(home, []string{"show", "pack", "--json"}, &out); err != nil {
		t.Fatal(err)
	}
	var s profile.ModShow
	if err := json.Unmarshal(out.Bytes(), &s); err != nil {
		t.Fatal(err)
	}
	if s.Kind != "mod_show" || s.Status != "on" || len(s.Profiles) != 1 || !s.Profiles[0].Ignored || len(s.Skills) != 1 || len(s.MCP) != 2 || len(s.MCP[0].Variables) != 1 || s.MCP[0].Variables[0] != "TOKEN" || len(s.Providers) != 1 || s.Providers[0].BaseURL != "https://example.test/v1" || strings.Contains(out.String(), "sensitive-value") {
		t.Fatal(out.String())
	}
	out.Reset()
	if err := modCommand(home, []string{"show", "missing", "--json"}, &out); err == nil || !strings.Contains(out.String(), "ModNotFound") {
		t.Fatal(out.String(), err)
	}
}
