package profile

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func canonicalTempDirectory(t *testing.T) string {
	t.Helper()
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestSavedDirectoryIdentityRefresh(t *testing.T) {
	primary, shared, other := canonicalTempDirectory(t), canonicalTempDirectory(t), canonicalTempDirectory(t)
	alias := filepath.Join(primary, "alias")
	if err := os.Symlink(shared, alias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	launch, err := (DirectoryLaunch{Added: []string{shared}, SuppressSaved: true}).Canonical(primary)
	if err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(alias, "child")
	saved := []string{alias, shared, missing}
	check := func(want ...DirectoryRow) {
		t.Helper()
		rows, err := launch.Rows(saved)
		if err != nil || !slices.Equal(rows, want) {
			t.Fatalf("rows = %+v, %v; want %+v", rows, err, want)
		}
	}
	active := DirectoryRow{Path: shared, Saved: true, CommandLine: true, Available: true, Active: true}
	check(active, DirectoryRow{Path: filepath.Join(shared, "child"), Saved: true})
	if err := os.Remove(alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, alias); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(other, "child"), 0700); err != nil {
		t.Fatal(err)
	}
	child := DirectoryRow{Path: filepath.Join(other, "child"), Saved: true, Available: true}
	check(active, child)
	backup := filepath.Join(primary, "original")
	if err := os.Rename(shared, backup); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Rename(backup, shared) })
	if err := os.Symlink(other, shared); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.Remove(shared) })
	active.Available, active.Active = false, false
	check(active, child)
}

func TestWorkspaceAliasMutation(t *testing.T) {
	root, shared, storage := canonicalTempDirectory(t), canonicalTempDirectory(t), canonicalTempDirectory(t)
	alias := filepath.Join(root, "alias")
	if err := os.Symlink(shared, alias); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	seed := func() {
		t.Helper()
		_, err := editSettings(storage, []string{"workspaces", root}, true, func(node map[string]any) (bool, error) {
			node["additional_directories"] = []string{alias, shared}
			return true, nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		action, operand string
		want            []string
	}{
		{"add", shared, []string{shared}},
		{"remove", alias, nil},
		{"remove", shared, nil},
		{"remove", "alias", nil},
	} {
		seed()
		_, changed, err := ChangeDirectories(storage, root, tc.action, tc.operand)
		if err != nil || !changed {
			t.Fatalf("%s %q: changed=%t err=%v", tc.action, tc.operand, changed, err)
		}
		got, err := SavedDirectories(storage, root)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Fatalf("saved = %q, %v; want %q", got, err, tc.want)
		}
		if len(tc.want) == 0 {
			data, err := os.ReadFile(filepath.Join(storage, SettingsFile))
			var document map[string]any
			if err != nil || json.Unmarshal(data, &document) != nil || len(document) != 0 {
				t.Fatalf("expected empty settings, got %q (%v)", data, err)
			}
		}
	}
}
