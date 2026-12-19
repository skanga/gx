package profile

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/testutil"
)

func TestInstallLocalMod(t *testing.T) {
	home, src, repo := testutil.Workspace(t), testutil.Workspace(t), t.TempDir()
	write := func(path, data string, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), mode); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(home, "settings.json"), `{"experimental":{"mods":true}}`, 0600)
	write(filepath.Join(src, "mod.json"), `{"name":"demo","version":"1"}`, 0600)
	agent := filepath.Join(src, "agents", "review", "profile.json")
	write(agent, `{"description":"Reviewer","model":"original"}`, 0600)
	write(filepath.Join(src, "bin", "check"), "test", 0700)
	write(filepath.Join(src, ".git", "config"), "private", 0600)
	probe := filepath.Join(home, "link-test")
	if err := os.Symlink(src, probe); err != nil {
		t.Skip(err)
	}
	os.Remove(probe)
	live := filepath.Join(home, "mods", "demo")
	yes := func(ModShow) error { return nil }
	assertAbsent := func() {
		t.Helper()
		if _, err := os.Lstat(live); !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
		entries, err := os.ReadDir(filepath.Join(home, "mods", ".store"))
		if err != nil || len(entries) != 0 {
			t.Fatal(entries, err)
		}
	}
	declined := errors.New("declined")
	_, err := InstallMod(context.Background(), home, src, func(s ModShow) error { return declined })
	if !errors.Is(err, declined) {
		t.Fatal(err)
	}
	assertAbsent()
	link := filepath.Join(src, "link")
	if err := os.Symlink(agent, link); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallMod(context.Background(), home, src, yes); err == nil {
		t.Fatal("accepted source symlink")
	}
	assertAbsent()
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	_, err = InstallMod(context.Background(), home, src, func(s ModShow) error {
		if len(s.Profiles) != 1 || s.Profiles[0].Name != "review" {
			t.Fatal(s)
		}
		write(agent, `{"description":"changed","model":"changed"}`, 0600)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{".git", "link"} {
		if _, err := os.Lstat(filepath.Join(live, name)); !errors.Is(err, os.ErrNotExist) {
			t.Fatal(name, err)
		}
	}
	p, err := LoadAgent(home, repo, "review")
	if err != nil || p.Model != "original" {
		t.Fatal(p, err)
	}
	info, err := ShowMod(home, "demo")
	if err != nil || info.Status != "on" || info.Source == nil || *info.Source != src {
		t.Fatal(info, err)
	}
	if err := SetModEnabled(home, "demo", false); err != nil {
		t.Fatal(err)
	}
	if _, err := InstallMod(context.Background(), home, src, yes); err == nil || !strings.Contains(err.Error(), "already installed") {
		t.Fatal(err)
	}
}

func TestManifestRejectsAmbiguousNestedDefinitions(t *testing.T) {
	for _, field := range []string{
		`"providers":{"demo":{"url":"first","url":"second"}}`,
		`"mcp":{"demo":{"command":"first","\u0063ommand":"second"}}`,
		`"mcp":{"a":{},"a":{}}`,
		`"description":"\ud800"`,
	} {
		if validModManifest("fixture", []byte(`{"name":"fixture","version":"1",`+field+"}")) {
			t.Errorf("accepted %s", field)
		}
	}
}
