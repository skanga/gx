package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/profile"
)

func TestModSkillCatalogAcrossUpdates(t *testing.T) {
	ctx := context.Background()
	storage, src, repo := t.TempDir(), t.TempDir(), t.TempDir()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", os.Getenv("HOME"))
	if err := os.Symlink(src, filepath.Join(storage, "probe")); err != nil {
		t.Skip(err)
	}
	write := func(path, value string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(value), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(storage, "settings.json"), `{"experimental":{"mods":true}}`)
	write(filepath.Join(src, "mod.json"), `{"name":"demo","version":"1"}`)
	skillPath := filepath.Join(src, "skills", "review", "SKILL.md")
	write(skillPath, "first version")
	w, err := Open(repo, filepath.Join(storage, "codex-auth.json"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := profile.InstallMod(ctx, storage, src, func(profile.ModShow) error { return nil }); err != nil {
		t.Fatal(err)
	}
	old, _, release := w.DiscoverSkillsPinned()
	defer release()
	if len(old) != 1 || old[0].ModName != "demo" {
		t.Fatal(old)
	}
	write(skillPath, "updated version")
	if _, err := profile.UpdateMod(ctx, storage, "demo", func(profile.ModShow, profile.ModChanges) error { return nil }); err != nil {
		t.Fatal(err)
	}
	read := func(catalog []Skill, want string) {
		t.Helper()
		if len(catalog) != 1 {
			t.Fatal(catalog)
		}
		call := model.Call{Name: "skill", Arguments: `{"location":"` + catalog[0].modelLocation() + `"}`}
		action, err := w.prepareSkill(call, catalog)
		if err != nil {
			t.Fatal(err)
		}
		body, err := action.Execute(ctx)
		if err != nil || !strings.Contains(body, want) {
			t.Fatal(body, err)
		}
	}
	read(w.SkillCatalog(), "updated version")
	if err := profile.SetModEnabled(storage, "demo", false); err != nil {
		t.Fatal(err)
	}
	if skills := w.SkillCatalog(); len(skills) != 0 {
		t.Fatal(skills)
	}
	read(old, "first version")
	if err := profile.RemoveMod(storage, "demo"); err != nil {
		t.Fatal(err)
	}
	read(old, "first version")
}
