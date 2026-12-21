package runner

import (
	"encoding/json"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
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

func TestSandboxProviderConfigDiagnostics(t *testing.T) {
	home := t.TempDir()
	for _, tc := range []struct{ data, home, want string }{
		{`not json`, home, `config: not valid JSON`},
		{`[]`, home, `config: must be a JSON object`},
		{`{"grace_ms":999}`, home, `grace_ms: must be from 1000 to 60000`},
		{`{"grace_ms":60001}`, home, `grace_ms: must be from 1000 to 60000`},
		{`{"grace_ms":1.5}`, home, `grace_ms: must be an integer`},
		{`{"grace_ms":"5000"}`, home, `grace_ms: must be an integer`},
		{`{"provider":"sandbox"}`, home, `provider: must be an array of strings`},
		{`{"provider":[]}`, home, `provider: must name a program`},
		{`{"provider":[1]}`, home, `provider[0]: must be a string`},
		{`{"provider":[""]}`, home, `provider[0]: must not be empty`},
		{`{"provider":["/bin/x",""]}`, home, `provider[1]: must not be empty`},
		{`{"provider":["bin/sandbox"]}`, home, `provider[0]: must be an absolute path or a bare program name`},
		{`{"provider":["/bin/sandbox/"]}`, home, `provider[0]: must name a program`},
		{`{"provider":["~/"]}`, home, `provider[0]: must name a program`},
		{`{"provider":["~/bin/sandbox"]}`, "", `provider[0]: ~/ needs a home folder`},
		{`{"provider_args":"--json"}`, home, `provider_args: must be an array of strings`},
		{`{"env":"PATH"}`, home, `env: must be an array of strings`},
		{`{"env":["1X"]}`, home, `env[0]: "1X" is not an environment variable name`},
		{`{"env":["A-B"]}`, home, `env[0]: "A-B" is not an environment variable name`},
		{`{"env":[""]}`, home, `env[0]: "" is not an environment variable name`},
		{`{"env":["PATH","PATH"]}`, home, `env[1]: duplicate "PATH"`},
		{`{"env":["VERCEL_TOKEN"]}`, home, `env[0]: "VERCEL_TOKEN" is a Vercel token name, and env refuses it`},
		{`{"env":["PATH","VERCEL_AUTH_TOKEN"]}`, home, `env[1]: "VERCEL_AUTH_TOKEN" is a Vercel token name, and env refuses it`},
		{`{"env":["VERCEL_OIDC_TOKEN"]}`, home, `env[0]: "VERCEL_OIDC_TOKEN" is a Vercel token name, and env refuses it`},
		{`{"remote":"x"}`, home, `remote: must be an object`},
		{`{"remote":{"backend":"vercel","extra":"x"}}`, home, `remote.extra: unknown key`},
		{`{"remote":{"team_id":"t"}}`, home, `remote.backend: required`},
		{`{"remote":{"backend":"aws"}}`, home, `remote.backend: must be "vercel"`},
		{`{"remote":{"backend":"vercel"}}`, home, `remote.team_id: required`},
		{`{"remote":{"backend":"vercel","team_id":1,"team_slug":"s","project_id":"p","project_name":"n","user_id":"u","confirmed_at":"c"}}`, home, `remote.team_id: must be a string`},
		{`{"remote":{"backend":"vercel","team_id":"t","team_slug":"s","project_id":"p","project_name":"n","user_id":"u"}}`, home, `remote.confirmed_at: required`},
		{`{"vcpus":3}`, home, `vcpus: must be 1, 2, 4, 6, or 8`},
		{`{"vcpus":"4"}`, home, `vcpus: must be 1, 2, 4, 6, or 8`},
		{`{"vcpus":10}`, home, `vcpus: must be 1, 2, 4, 6, or 8`},
		{`{"profiles":[]}`, home, `profiles: must be an object`},
		{`{"profiles":{"Media":[]}}`, home, `profiles["Media"]: name must be 1 to 40 characters of a-z, 0-9, _, or -`},
		{`{"profiles":{"media":"--gpu"}}`, home, `profiles["media"]: must be an array of strings`},
		{`{"include":[]}`, home, `include: must be an object`},
		{`{"include":{"repo":[]}}`, home, `include["repo"]: folder must be absolute or start with ~/`},
		{`{"include":{"~/a/../b":[]}}`, home, `include["~/a/../b"]: folder must not contain .. segments`},
		{`{"include":{"~/a":"x"}}`, home, `include["~/a"]: must be an array of strings`},
		{`{"include":{"~/a":[1]}}`, home, `include["~/a"][0]: must be a string`},
		{`{"include":{"~/a":[""]}}`, home, `include["~/a"][0]: must not be empty`},
		{`{"include":{"~/a":["/etc/hosts"]}}`, home, `include["~/a"][0]: must be a relative path`},
		{`{"include":{"~/a":["b/../c"]}}`, home, `include["~/a"][0]: must not contain .. segments`},
		{`{"include":{"~/a":[".git/config"]}}`, home, `include["~/a"][0]: must not contain a .git component`},
		{`{"include":{"~/a":["x/.GIT/y"]}}`, home, `include["~/a"][0]: must not contain a .git component`},
		{`{"bring_back":{"~/a":["/x"]}}`, home, `bring_back["~/a"][0]: must be a relative path`},
		{`{"include":{"~/a":["."]}}`, home, `include["~/a"][0]: must not contain . segments`},
		{`{"include":{"~/a":["./a"]}}`, home, `include["~/a"][0]: must not contain . segments`},
		{`{"include":{"~/a":["a/./b"]}}`, home, `include["~/a"][0]: must not contain . segments`},
		{`{"include":{"~/a":["a//b"]}}`, home, `include["~/a"][0]: must not contain empty segments`},
		{`{"include":{"~/a":["zig-out/bin/"]}}`, home, `include["~/a"][0]: must not end with /`},
		{`{"bring_back":{"~/a":["out/"]}}`, home, `bring_back["~/a"][0]: must not end with /`},
		{`{"bring_back":{"~/a":["./x"]}}`, home, `bring_back["~/a"][0]: must not contain . segments`},
	} {
		if _, err := parseConfig([]byte(tc.data), tc.home); err == nil || err.Error() != tc.want {
			t.Errorf("%s: got %v, want %s", tc.data, err, tc.want)
		}
	}
}

func TestSandboxEnvNames(t *testing.T) {
	long := strings.Repeat("A", 64)
	cfg, err := parseConfig([]byte(`{"env":["`+long+`","VERCEL_PROJECT_ID"]}`), "")
	if err != nil || len(cfg.Env) != 2 {
		t.Fatalf("valid names: %v", err)
	}
	if _, err := parseConfig([]byte(`{"env":["`+long+`B"]}`), ""); err == nil || err.Error() != "env[0]: longer than 64 characters" {
		t.Fatalf("oversize name: %v", err)
	}
	for _, data := range []string{`{"env":["vercel_token"]}`, `{"env":["Path","PATH"]}`} {
		_, err := parseConfig([]byte(data), "")
		if (err != nil) != (runtime.GOOS == "windows") {
			t.Fatalf("case sensitivity on %s for %s: %v", runtime.GOOS, data, err)
		}
	}
}
