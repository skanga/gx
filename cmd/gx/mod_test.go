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
