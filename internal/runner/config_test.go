package runner

import (
	"encoding/json"
	"fmt"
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

func TestSandboxRuleDiagnostics(t *testing.T) {
	for _, tc := range []struct{ rule, message string }{
		{`null`, "rules[1]: must be an object"},
		{`{"command":"ls","placement":"remote"}`, "rules[1].placement: unknown key"},
		{`{"command":"ls"}`, "rules[1].runner: required"},
		{`{"runner":"local"}`, "rules[1].command: required"},
		{`{"command":1,"runner":"local"}`, "rules[1].command: must be a string"},
		{`{"command":"  ","runner":"local"}`, "rules[1].command: must not be empty"},
		{`{"command":"ls","runner":null}`, "rules[1].runner: must be a string"},
		{`{"command":"ls","runner":"sandbox"}`, `rules[1].runner: unknown runner "sandbox"`},
		{`{"command":"ls","runner":"isolated:media"}`, `rules[1].runner: profile "media" is not in profiles`},
		{`{"command":"ls","runner":"isolated:Media"}`, `rules[1].runner: profile name "Media" must be 1 to 40 characters of a-z, 0-9, _, or -`},
	} {
		data := `{"rules":[{"command":"test","runner":"local"},` + tc.rule + `]}`
		if _, err := parseConfig([]byte(data), t.TempDir()); err == nil || err.Error() != tc.message {
			t.Errorf("%s: got %v, want %s", tc.rule, err, tc.message)
		}
	}
}

func TestSandboxWorkspaceDiagnostics(t *testing.T) {
	sep := string(filepath.Separator)
	root := t.TempDir()
	for _, tc := range []struct {
		folder  string
		target  any
		problem string
	}{
		{"relative", "local", "folder must be absolute or start with ~/"},
		{"~/repo", "local", "~/ needs a home folder"},
		{root + sep + "part" + sep + ".." + sep + "repo", "remote", "folder must not contain .. segments"},
		{root, 42, "must be a runner string"},
		{root, "sandbox", `unknown runner "sandbox"`},
	} {
		data, err := json.Marshal(map[string]map[string]any{"workspaces": {tc.folder: tc.target}})
		if err != nil {
			t.Fatal(err)
		}
		want := fmt.Sprintf("workspaces[%q]: %s", tc.folder, tc.problem)
		if _, err := parseConfig(data, ""); err == nil || err.Error() != want {
			t.Errorf("got %v, want %s", err, want)
		}
	}
}
