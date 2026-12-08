package runner

import (
	"path/filepath"
	"testing"
)

func TestPlacementFromProfile(t *testing.T) {
	home := t.TempDir()
	cfg, err := parseConfig([]byte(`{
		"profiles":{"tight":["--limit","2"]},
		"provider":["~/bin/provider","run-helper"],"provider_args":["--verbose"],
		"rules":[{"command":"test *","runner":"remote"},{"command":"test ??","runner":"isolated:tight"}],
		"workspaces":{"~/repo":"isolated","~/repo/public":"local"},"vcpus":4,
		"env":["CI"],"include":{"~/repo":["generated/input"]},"bring_back":{"~/repo":["out"]},
		"remote":{"backend":"vercel","team_id":"t","team_slug":"acme","project_id":"p","project_name":"service","user_id":"u","confirmed_at":"time"}
	}`), home)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Remote.TeamSlug != "acme" || cfg.Provider[0] != filepath.ToSlash(home)+"/bin/provider" || cfg.GraceMS != 5000 {
		t.Fatal(cfg)
	}
	for _, tc := range []struct{ root, command, request, want string }{
		{"repo", "  test xy ", "remote", "isolated:tight"},
		{"repo", "test abc", "local", "isolated"},
		{"repo/public", "test xyz", "local", "remote"},
		{"repo/public", "other", "remote", "remote"},
		{"repo2", "other", "", "local"},
	} {
		if got, _ := cfg.Placement(filepath.Join(home, tc.root), tc.command, tc.request); got != tc.want {
			t.Errorf("%+v: got %q", tc, got)
		}
	}
}

func TestInvalidConfig(t *testing.T) {
	for _, data := range []string{
		`null`, `{"other":true}`, `{"env":[],"env":[]}`, `{"provider":["relative/path"]}`,
		`{"provider":[null]}`, `{"grace_ms":999}`, `{"vcpus":3}`,
		`{"env":["VERCEL_TOKEN"]}`, `{"env":["A","A"]}`, `{"workspaces":{"relative":"remote"}}`,
		`{"env":["2BAD"]}`, `{"rules":[{"command":"*","runner":"isolated:missing"}]}`,
		`{"include":{"~/repo":[".GIT/config"]}}`, `{"bring_back":{"~/repo":["a/../b"]}}`,
		`{"profiles":{"Bad":[]}}`, `{"remote":{"backend":"vercel"}}`,
	} {
		if _, err := parseConfig([]byte(data), t.TempDir()); err == nil {
			t.Errorf("accepted %s", data)
		}
	}
}
