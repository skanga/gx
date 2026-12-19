package profile

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"gx/internal/testutil"
)

func TestUpdatePreservesReviewedVersion(t *testing.T) {
	ctx := context.Background()
	home, src := testutil.Workspace(t), t.TempDir()
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(home, "settings.json"), `{"experimental":{"mods":true}}`)
	write(filepath.Join(src, "mod.json"), `{"name":"demo","version":"1"}`)
	if err := os.Symlink(src, filepath.Join(home, "probe")); err != nil {
		t.Skip(err)
	}
	if _, err := InstallMod(ctx, home, src, func(ModShow) error { return nil }); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(home, "mods")
	old, err := filepath.EvalSymlinks(filepath.Join(root, "demo"))
	if err != nil {
		t.Fatal(err)
	}
	pin, err := pinMod(root, filepath.Base(old))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { pin.Close() })
	write(filepath.Join(src, "mod.json"), `{"name":"demo","version":"2","mcp":{"remote":{"type":"http","url":"https://example.test","headers":{"X-Value":"one"}}}}`)
	reject := errors.New("no")
	if _, err = UpdateMod(ctx, home, "demo", func(s ModShow, d ModChanges) error {
		if !d.MCP || d.Files {
			t.Fatal(d)
		}
		return reject
	}); !errors.Is(err, reject) {
		t.Fatal(err)
	}
	shown, err := ShowMod(home, "demo")
	if err != nil || *shown.Version != "1" {
		t.Fatal(shown, err)
	}
	if _, err = UpdateMod(ctx, home, "demo", func(ModShow, ModChanges) error { return SetModEnabled(home, "demo", false) }); err != nil {
		t.Fatal(err)
	}
	shown, err = ShowMod(home, "demo")
	if err != nil || shown.On || *shown.Version != "2" {
		t.Fatal(shown, err)
	}
	if _, err = os.Stat(old); err != nil {
		t.Fatal("removed pinned version", err)
	}
	pin.Close()
	write(filepath.Join(src, "mod.json"), `{"name":"demo","version":"3","mcp":{"remote":{"type":"http","url":"https://example.test","headers":{"X-Value":"two"}}}}`)
	if _, err = UpdateMod(ctx, home, "demo", func(s ModShow, d ModChanges) error {
		if !d.MCP {
			t.Fatal("missed changed HTTP header value")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err = os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("left unused version", err)
	}
}

func TestRemoveModUnlinksBeforeLastReaderReleases(t *testing.T) {
	ctx := context.Background()
	home, source := testutil.Workspace(t), t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(`{"experimental":{"mods":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(source, filepath.Join(home, "probe")); err != nil {
		t.Skip(err)
	}
	install := func(name string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(source, "mod.json"), []byte(`{"name":"`+name+`","version":"1"}`), 0600); err != nil {
			t.Fatal(err)
		}
		if _, err := InstallMod(ctx, home, source, func(ModShow) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	install("demo")
	root := filepath.Join(home, "mods")
	target, err := os.Readlink(filepath.Join(root, "demo"))
	if err != nil {
		t.Fatal(err)
	}
	pin, err := pinMod(root, filepath.Base(target))
	if err != nil {
		t.Fatal(err)
	}
	defer pin.Close()
	if err := SetModEnabled(home, "demo", false); err != nil {
		t.Fatal(err)
	}
	if err := RemoveMod(home, "demo"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(filepath.Join(root, "demo.off")); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("disabled link remains", err)
	}
	version := filepath.Join(root, target)
	if _, err := os.Stat(version); err != nil {
		t.Fatal("pinned version lost", err)
	}
	pin.Close()
	install("another")
	if _, err := os.Lstat(version); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("retired version remains", err)
	}
	if _, err := os.Stat(filepath.Join(source, "mod.json")); err != nil {
		t.Fatal("source lost", err)
	}
}
