package capture

import (
	"slices"
	"testing"
)

func TestTrackedAndUntrackedSelection(t *testing.T) {
	// Ported from fx workspace_capture.zig. The count limit applies after
	// sensitivity, size and existence checks, and only to untracked paths.
	entries := []candidate{
		{path: "vendor/a"}, {path: "src/z"}, {path: "doc"}, {path: "build/b"}, {path: "a.key"}, {path: "staged/.env", tracked: true, newInIndex: true},
		{path: ".env", tracked: true, size: 100}, {path: "sparse", tracked: true, skipWorktree: true, missing: true}, {path: "deleted", tracked: true, missing: true},
		{path: "present-submodule", tracked: true, gitlink: true}, {path: "nested", gitlink: true}, {path: "gone", missing: true}, {path: "keydata", privateKey: true},
		{path: "too-big", size: 11}, {path: "boundary", size: 10},
	}
	got, err := selectPaths(entries, []string{"old", "deleted", "old", "gone", "sparse", "src/z"}, 10, 4)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got.read, []string{".env", "boundary", "build/b", "doc", "present-submodule", "src/z"}) ||
		!slices.Equal(got.keepIndex, []string{"sparse"}) || !slices.Equal(got.remove, []string{"deleted", "gone", "old", "staged/.env"}) {
		t.Fatalf("selection = %+v", got)
	}
	want := []exclusion{{"a.key", "sensitive"}, {"gone", "missing"}, {"keydata", "sensitive"}, {"nested", "submodule"}, {"present-submodule", "submodule"}, {"staged/.env", "sensitive"}, {"too-big", "too_large"}, {"vendor/a", "file_limit"}}
	if !slices.Equal(got.excluded, want) {
		t.Fatal(got.excluded)
	}
}

func TestCapturePaths(t *testing.T) {
	for _, p := range []string{"", "/a", "a//b", "a/", "./a", "a/../b", "a/.Git/index", "a\x00b"} {
		if _, err := selectPaths([]candidate{{path: p}}, nil, 10, 1); err == nil {
			t.Errorf("accepted candidate %q", p)
		}
		if _, err := selectPaths(nil, []string{p}, 10, 1); err == nil {
			t.Errorf("accepted prior path %q", p)
		}
	}
	for _, p := range []string{"line\nbreak", "tab\tfile", "src/ñ", "-flag", ".github/config", "bad\xffname"} {
		if !validPath(p) {
			t.Errorf("refused %q", p)
		}
	}
	if _, err := selectPaths([]candidate{{path: "x"}, {path: "x", tracked: true}}, nil, 10, 1); err == nil {
		t.Fatal("accepted duplicate")
	}
	for _, p := range []string{".ENV", ".env.local", "app/.NPMRC", ".ssh/known_hosts", "nested/.AWS/config", "a/.config/GCLOUD/b", "a/.docker/Config.json", "a/.kube/config", "a/ID_ED25519.pub", "main.tfvars.json", ".zsh_history", "service-account-a.JSON"} {
		if !sensitive(p) {
			t.Errorf("exposed %q", p)
		}
	}
	for _, p := range []string{"a/docker/config.json", "a/config", ".config/mygcloud/x", "envrc", "README.md", "service-accounts.md", "history", "secrets.example"} {
		if sensitive(p) {
			t.Errorf("omitted %q", p)
		}
	}
	for _, p := range []string{"APP/NODE_MODULES/a", "vendor/index", "a/.venv/x", "a/.zig-cache/o"} {
		if !generated(p) {
			t.Error(p)
		}
	}
	for _, p := range []string{"dist", "vendor.go", "a/building/x"} {
		if generated(p) {
			t.Error(p)
		}
	}
}
