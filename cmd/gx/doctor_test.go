package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/provider"
	"gx/internal/session"
	"gx/internal/testutil"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestDoctorFixture(t *testing.T) {
	marker := os.Getenv("GX_DOCTOR_FIXTURE")
	if marker == "" {
		return
	}
	if err := os.WriteFile(marker, []byte("started"), 0600); err != nil {
		os.Exit(1)
	}
	if os.Getenv("GX_DOCTOR_STALL") == "1" {
		time.Sleep(time.Minute)
		os.Exit(1)
	}
	scan := bufio.NewScanner(os.Stdin)
	for scan.Scan() {
		var req struct {
			Method string
			ID     json.RawMessage
		}
		if json.Unmarshal(scan.Bytes(), &req) != nil {
			os.Exit(1)
		}
		var result any
		switch req.Method {
		case "server/discover":
			result = map[string]any{"resultType": "complete", "supportedVersions": []string{"2026-07-28"}, "capabilities": map[string]any{"tools": map[string]any{}}}
		case "tools/list":
			if filepath.Base(marker) == "refused" {
				json.NewEncoder(os.Stdout).Encode(map[string]any{"jsonrpc": "2.0", "error": map[string]any{"code": -32601, "message": "private-sample"}, "id": req.ID})
				continue
			}
			result = map[string]any{"resultType": "complete", "tools": []any{map[string]any{"name": "ping", "inputSchema": map[string]any{"type": "object"}}}}
		default:
			continue
		}
		json.NewEncoder(os.Stdout).Encode(map[string]any{"jsonrpc": "2.0", "result": result, "id": req.ID})
	}
	os.Exit(0)
}

func TestDoctorCLI(t *testing.T) {
	repo, home := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	fixture := func(marker string) any {
		return map[string]any{"command": exe, "args": []string{"-test.run=^TestDoctorFixture$"}, "env": map[string]string{"GX_DOCTOR_FIXTURE": filepath.Join(home, marker)}}
	}
	write := func(file string, v any) {
		t.Helper()
		raw, err := json.Marshal(v)
		if err == nil {
			err = os.WriteFile(file, raw, 0600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	active := map[string]any{"ready": fixture("started")}
	write(filepath.Join(home, "mcp.json"), map[string]any{"mcp": active})
	write(filepath.Join(repo, ".mcp.json"), map[string]any{"mcpServers": map[string]any{"unapproved": fixture("denied")}})
	run := func(code int, args ...string) string {
		t.Helper()
		cmd := exec.Command(exe, append([]string{"-test.run=^TestAskProcess$", "--", "doctor"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_MODEL=fixture", "GX_HOME="+home, "GX_MODE=ask", "GX_PROVIDER=chat", "GX_API_KEY=private-sample", "GX_BASE_URL=https://configured.invalid")
		raw, _ := cmd.CombinedOutput()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code || strings.Contains(string(raw), "private-sample") {
			t.Fatalf("%v: %v %s", args, cmd.ProcessState, raw)
		}
		return string(raw)
	}
	check := func(code int) diagnosis {
		t.Helper()
		raw := run(code, "--deep", "--json")
		var d diagnosis
		if err := json.Unmarshal([]byte(raw), &d); err != nil || d.Kind != "doctor" || d.OK+d.Warnings+d.Failures != len(d.Checks) {
			t.Fatal(raw, err)
		}
		for _, c := range d.Checks {
			if c.Status != "ok" && c.Fix == "" {
				t.Fatal(c)
			}
		}
		return d
	}
	d := check(0)
	if d.MCP.ConnectionCheck != "checked" || len(d.MCP.Servers) != 2 || d.MCP.Servers[0].Connection != "ready" || d.MCP.Servers[1].Connection != "not_checked" {
		t.Fatal(d)
	}
	if _, err := os.Stat(filepath.Join(home, "started")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(home, "denied")); !os.IsNotExist(err) {
		t.Fatal("unapproved server launched", err)
	}
	active["refused"] = fixture("refused")
	active["broken"] = map[string]any{"command": filepath.Join(home, "private-sample")}
	write(filepath.Join(home, "mcp.json"), map[string]any{"mcp": active})
	d = check(1)
	found := false
	for _, c := range d.Checks {
		if c.Detail == "broken did not start" && c.Fix == "gx mcp show broken" {
			found = true
		}
	}
	if !found || d.Failures != 1 {
		t.Fatal(d)
	}
	for _, s := range d.MCP.Servers {
		if s.Name == "broken" && s.Connection != "failed" {
			t.Fatal(s)
		}
	}
	text := run(1)
	for _, want := range []string{"refused ready, 0 tools", "broken did not start", "ready ready, 1 tool", "gx mcp approve unapproved", "fix: gx mcp show broken", "1 failure"} {
		if !strings.Contains(text, want) {
			t.Fatal(text)
		}
	}
	delete(active, "refused")
	delete(active, "broken")
	active["slow"] = map[string]any{"command": exe, "args": []string{"-test.run=^TestDoctorFixture$"}, "startup_timeout_ms": 100, "env": map[string]string{"GX_DOCTOR_FIXTURE": filepath.Join(home, "slow"), "GX_DOCTOR_STALL": "1"}}
	write(filepath.Join(home, "mcp.json"), map[string]any{"mcp": active})
	d = check(1)
	for _, server := range d.MCP.Servers {
		if server.Name == "slow" && server.Connection != "timed_out" {
			t.Fatal(server)
		}
	}
	delete(active, "slow")
	write(filepath.Join(home, "mcp.json"), map[string]any{"mcp": active})
	absRepo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := session.Open(home, absRepo, false)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []model.Message{{Role: "user", Content: "question"}, {Role: "assistant", Content: "answer"}} {
		if err := sess.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	if err := sess.Close(); err != nil {
		t.Fatal(err)
	}
	paths, err := filepath.Glob(filepath.Join(home, "sessions", "*", sess.ID()+".json"))
	if err != nil || len(paths) != 1 {
		t.Fatal(paths, err)
	}
	raw, err := os.ReadFile(paths[0])
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(paths[0], bytes.ReplaceAll(raw, []byte("answer"), []byte("answ3r")), 0600); err != nil {
		t.Fatal(err)
	}
	run(0, "--json")
	if report := run(1, "--deep", "--json"); !strings.Contains(report, "gx session recover "+sess.ID()) {
		t.Fatal(report)
	}
	repo = filepath.Join(repo, "nested")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	d = check(1)
	if d.Workspace != filepath.Join(absRepo, "nested") {
		t.Fatal(d.Workspace)
	}
	if raw := run(2, "--jsno", "--json"); !strings.Contains(raw, "InvalidLocalSurfaceArgs") {
		t.Fatal(raw)
	}
}

func TestStatusAndDoctorReportWorkspaceHooks(t *testing.T) {
	repo, home := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(exe, append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_MODEL=fixture", "GX_HOME="+home, "GX_PROVIDER=chat", "GX_API_KEY=fixture")
		raw, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v: %s", args, err, raw)
		}
		return string(raw)
	}
	hooks := filepath.Join(repo, ".gx", "hooks.json")
	if err := os.Mkdir(filepath.Dir(hooks), 0700); err != nil {
		t.Fatal(err)
	}
	const doc = `{"hooks":{"PreToolUse":[{"hooks":[{"type":"command","command":"true","id":"guard"}]}]}}`
	if err := os.WriteFile(hooks, []byte(doc), 0600); err != nil {
		t.Fatal(err)
	}
	expect := func(want hookSummary, text, severity string) {
		t.Helper()
		var status struct{ Hooks *hookSummary }

		if err := json.Unmarshal([]byte(run("status", "--json")), &status); err != nil {
			t.Fatal(err)
		}
		h := status.Hooks
		if h == nil || *h != want {
			t.Fatalf("hook status: %+v", h)
		}
		if got := run("status"); !strings.Contains(got, "[status] hooks="+text+"\n") {
			t.Fatal(got)
		}
		var d diagnosis
		if err := json.Unmarshal([]byte(run("doctor", "--json")), &d); err != nil {
			t.Fatal(err)
		}
		for _, c := range d.Checks {
			if c.Name == "hooks" {
				if c.Status != severity {
					t.Fatal(c)
				}
				return
			}
		}
		t.Fatal("missing hooks check")
	}
	expect(hookSummary{Count: 1, Waiting: 1}, "off (experimental.hooks)", "ok")
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(`{"experimental":{"hooks":true}}`), 0600); err != nil {
		t.Fatal(err)
	}
	expect(hookSummary{Enabled: true, Count: 1, Waiting: 1}, "1 (0 trusted, 1 waiting for trust)", "ok")
	run("hook", "trust")
	expect(hookSummary{Enabled: true, Count: 1, Trusted: 1}, "1 (1 trusted, 0 waiting for trust)", "ok")
	if err := os.WriteFile(hooks, []byte(strings.Replace(doc, "true", "false", 1)), 0600); err != nil {
		t.Fatal(err)
	}
	expect(hookSummary{Enabled: true, Count: 1, Changed: 1}, "1 (0 trusted, 0 waiting for trust, 1 changed)", "ok")
	run("hook", "disable", "guard")
	expect(hookSummary{Enabled: true, Count: 1, Disabled: 1}, "1 (0 trusted, 0 waiting for trust, 1 disabled)", "ok")
	if err := os.WriteFile(hooks, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	expect(hookSummary{Enabled: true, Problems: 1}, "0 (0 trusted, 0 waiting for trust, 1 problem)", "warn")
	if err := os.WriteFile(filepath.Join(home, "hooks-trust.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	expect(hookSummary{Enabled: true, Problems: 2, TrustRefused: true}, "0 (0 trusted, 0 waiting for trust, 2 problems; the trust file was refused)", "warn")
}

func TestDoctorListsEverySkippedSkill(t *testing.T) {
	repo, home := testutil.Workspace(t), t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"a", "b", "c", "d", "e"} {
		dir := filepath.Join(repo, ".agents", "skills", name)
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("---\nname: a/../x\n---\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(exe, "-test.run=^TestAskProcess$", "--", "doctor", "--json")
	cmd.Dir = repo
	cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_PROVIDER=chat", "GX_MODEL=fixture", "GX_API_KEY=fixture", "GX_BASE_URL=http://127.0.0.1:1", "HOME="+home, "USERPROFILE="+home, "GX_HOME="+filepath.Join(home, "state"))
	raw, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v: %s", err, raw)
	}
	var report diagnosis
	if err := json.Unmarshal(raw, &report); err != nil {
		t.Fatal(err)
	}
	var count int
	for _, check := range report.Checks {
		if check.Name != "skills" {
			continue
		}
		if check.Status != "warn" || !strings.Contains(check.Detail, filepath.Join(repo, ".agents", "skills")) || !strings.Contains(check.Detail, "SKILL.md frontmatter is invalid") || check.Fix != "use one safe name and a short description in its frontmatter" {
			t.Fatalf("%+v", check)
		}
		count++
	}
	if count != 5 {
		t.Fatalf("expected five skill rows, got %d", count)
	}
}

func TestDoctorCountsSessionsOutsideLaunchWorkspace(t *testing.T) {
	repo, other, storage := t.TempDir(), t.TempDir(), t.TempDir()
	s, err := session.Open(storage, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Append(model.Message{Role: "user", Content: "saved in another checkout"}); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	var d diagnosis
	d.sessions(context.Background(), storage, other, true)
	if d.Failures != 0 {
		t.Fatal(d.Checks)
	}
	for _, check := range d.Checks {
		if check.Detail == "1 saved session(s); latest="+s.ID() {
			return
		}
	}
	t.Fatal(d.Checks)
}

func TestDoctorProviderStartup(t *testing.T) {
	storage := t.TempDir()
	t.Setenv("GX_HOME", storage)
	t.Setenv("GX_DOCTOR_TEST_TOKEN", "")
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name                              string
		client                            *provider.Client
		model, startup, auth, detail, fix string
	}{
		{"gateway", &provider.Client{Protocol: "gateway", APIKey: "fixture"}, provider.GatewayDefaultModel, "ok", "", "", ""},
		{"google", &provider.Client{Protocol: "google", APIKey: "fixture"}, provider.GoogleDefaultModel, "ok", "ok", "API key", ""},
		{"codex", &provider.Client{Protocol: "codex", AuthPath: filepath.Join(storage, "absent")}, "", "fail", "fail", "Codex subscription", "gx login codex"},
		{"configured", &provider.Client{Protocol: "local", Connection: &profile.ModProvider{}}, "", "fail", "ok", "auth type none", ""},
		{"bearer", &provider.Client{Protocol: "local", Connection: &profile.ModProvider{Sends: []profile.ModSend{{Header: "Authorization", Env: "GX_DOCTOR_TEST_TOKEN"}}}}, "", "fail", "fail", "configured provider credential", "check the connection's auth in $GX_HOME/settings.json"},
		{"helper", &provider.Client{Protocol: "local", Connection: &profile.ModProvider{Command: []string{executable}}}, "", "fail", "ok", "executable)", ""},
		{"missing helper", &provider.Client{Protocol: "local", Connection: &profile.ModProvider{Command: []string{filepath.Join(storage, "missing")}}}, "", "fail", "fail", "not found or not executable", "check providers.local.auth.command in $GX_HOME/settings.json or PATH"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var d diagnosis
			d.checkProvider(storage, tc.client)
			if d.Model != tc.model || len(d.Checks) != 2 || d.Checks[0].Name != "startup" || d.Checks[0].Status != tc.startup {
				t.Fatalf("%+v", d)
			}
			if got := d.Checks[1]; tc.auth != "" && (got.Name != "auth" || got.Status != tc.auth || !strings.Contains(got.Detail, tc.detail) || got.Fix != tc.fix) {
				t.Fatalf("%+v", got)
			}
		})
	}
}

func TestDoctorGitHubProbe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("fixture uses a POSIX shell")
	}
	if workflowGitExecutable() == "" {
		t.Skip("system git unavailable")
	}
	root, bin := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(root, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	subdir := filepath.Join(root, "nested")
	if err := os.Mkdir(subdir, 0700); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ code, status, detail, fix string }{
		{"missing", "warn", "GitHub CLI not found on PATH; gx pr --create and gx issue --create need it", "install gh from https://cli.github.com"},
		{"0", "ok", "gh can use this repository", ""},
		{"4", "warn", "gh is not signed in for this repository", "gh auth login"},
		{"1", "warn", "gh could not use this repository", "run gh repo view to see why"},
	} {
		t.Run(tc.code, func(t *testing.T) {
			if tc.code != "missing" {
				script := `#!/bin/sh
[ "$*" = "repo view --json url" ] && [ "$GH_PROMPT_DISABLED" = 1 ] && [ "$GH_NO_UPDATE_NOTIFIER" = 1 ] || exit 99
echo private-fixture >&2
exit ` + tc.code + "\n"
				if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(script), 0700); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command(exe, "-test.run=^TestAskProcess$", "--", "doctor", "--json")
			cmd.Dir = subdir
			cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "HOME="+t.TempDir(), "GX_HOME="+t.TempDir(), "GX_PROVIDER=chat", "GX_MODEL=test", "GX_BASE_URL=https://fixture.invalid", "PATH="+bin)
			raw, err := cmd.CombinedOutput()
			var d diagnosis
			if err != nil || json.Unmarshal(raw, &d) != nil || strings.Contains(string(raw), "private-fixture") {
				t.Fatalf("%s: %v", raw, err)
			}
			seen := 0
			for _, c := range d.Checks {
				switch c.Name {
				case "git":
					if c.Status != "ok" {
						t.Fatal(c)
					}
					seen++
				case "gh":
					if c.Status != tc.status || c.Detail != tc.detail || c.Fix != tc.fix {
						t.Fatal(c)
					}
					seen++
				}
			}
			if seen != 2 {
				t.Fatal(d.Checks)
			}
		})
	}
}

func TestDoctorEnvironmentFallbacks(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	home, work := t.TempDir(), t.TempDir()
	for _, tc := range []struct{ name, settings, mode, steps, detail string }{
		{"defaults", "", "auto", "no step limit", "no config files"},
		{"saved", `{"permission_mode":"ask","max_agent_steps":37}`, "ask", "37", "loaded config from $GX_HOME/settings.json"},
		{"malformed", `{not json`, "auto", "no step limit", "$GX_HOME/settings.json is ignored"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			if tc.settings != "" {
				if err := os.WriteFile(filepath.Join(root, "settings.json"), []byte(tc.settings), 0600); err != nil {
					t.Fatal(err)
				}
			}
			cmd := exec.Command(exe, "-test.run=^TestAskProcess$", "--", "doctor", "--json")
			cmd.Dir = work
			cmd.Env = append(os.Environ(), "HOME="+home, "GX_HOME="+root, "GX_ASK_CHILD=1", "GX_PROVIDER=chat", "GX_API_KEY=fixture", "GX_MODEL=fixture", "GX_BASE_URL=https://configured.invalid", "GX_MODE=", "GX_PERMISSION_MODE=garbage", "GX_MAX_AGENT_STEPS=abc", "PATH="+home)
			raw, err := cmd.CombinedOutput()
			var d diagnosis
			if json.Unmarshal(raw, &d) != nil || d.Mode != tc.mode || d.Warnings < 2 {
				t.Fatalf("doctor: %v %s", err, raw)
			}
			for _, want := range []string{tc.detail, "GX_PERMISSION_MODE=garbage is not a mode; gx uses " + tc.mode, "GX_MAX_AGENT_STEPS=abc is not a whole number; gx uses " + tc.steps} {
				if !strings.Contains(string(raw), want) {
					t.Fatalf("missing %q in %s", want, raw)
				}
			}
			if tc.name == "malformed" && d.Failures == 0 {
				t.Fatal("malformed settings passed")
			}
		})
	}
}

func TestDoctorSettingsLayers(t *testing.T) {
	home, work := t.TempDir(), t.TempDir()
	t.Setenv("GX_HOME", home)
	for _, tc := range []struct {
		user, project string
		ok, fail      int
	}{
		{"{}", "{}", 1, 0}, {"{}", "[]", 1, 1}, {"{", "[]", 0, 2}, {"null", "{}", 1, 1},
	} {
		for path, data := range map[string]string{filepath.Join(home, "settings.json"): tc.user, filepath.Join(work, ".gx.json"): tc.project} {
			if err := os.WriteFile(path, []byte(data), 0600); err != nil {
				t.Fatal(err)
			}
		}
		var d diagnosis
		d.checkSettings(home, work, nil)
		if d.OK != tc.ok || d.Failures != tc.fail || tc.ok > 0 && d.Checks[0].Status != "ok" {
			t.Fatalf("%+v: %+v", tc, d.Checks)
		}
		for _, c := range d.Checks {
			if c.Status == "fail" && !strings.Contains(c.Detail, "malformed_settings") {
				t.Fatal(c)
			}
		}
	}
}

func TestDoctorMultipleInstalls(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("requires symlinks")
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	a, b, alias, current := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	for _, dir := range []string{a, b} {
		if err := os.WriteFile(filepath.Join(dir, "gx"), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for dir, target := range map[string]string{alias: filepath.Join(a, "gx"), current: self} {
		if err := os.Symlink(target, filepath.Join(dir, "gx")); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", strings.Join([]string{current, a, a, alias, b}, string(os.PathListSeparator)))
	var d diagnosis
	d.checkInstall()
	if d.OK != 1 || d.Warnings != 2 || !strings.Contains(d.Checks[1].Detail, a) || !strings.Contains(d.Checks[2].Detail, b) {
		t.Fatal(d.Checks)
	}
}

func TestDoctorModClashes(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	write := func(root, name, body string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(repo, filepath.Join(home, "probe")); err != nil {
		t.Skip(err)
	}
	write(home, "settings.json", `{"experimental":{"mods":true}}`)
	for _, name := range []string{"beta", "alpha"} {
		root := t.TempDir()
		write(root, "mod.json", `{"name":"`+name+`","version":"1","mcp":{"toolserver":{"command":"unused"}}}`)
		write(root, "agents/review/profile.json", `{"description":"Review changes"}`)
		write(root, "themes/ocean.json", `{}`)
		if _, err := profile.InstallMod(context.Background(), home, root, func(profile.ModShow) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string) {
		t.Helper()
		cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "doctor", "--json")
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+home, "GX_MODEL=fixture", "GX_PROVIDER=chat", "GX_API_KEY=fixture", "GX_BASE_URL=https://configured.invalid")
		out, err := cmd.Output()
		var d diagnosis
		if err != nil || json.Unmarshal(out, &d) != nil || d.Failures != 0 {
			t.Fatalf("doctor: %v %s", err, out)
		}
		var got []string
		for _, c := range d.Checks {
			if strings.Contains(c.Detail, "defined by multiple mods") {
				if c.Status != "warn" || !strings.HasSuffix(c.Detail, "(alpha, beta), so neither loads") || !strings.Contains(c.Fix, "$GX_HOME/") {
					t.Fatal(c)
				}
				got = append(got, c.Name)
			}
		}
		if strings.Join(got, ",") != want {
			t.Fatalf("got %v, want %s", got, want)
		}
	}
	check("profiles,themes,mcp")
	write(home, "agents/review/profile.json", `{"description":"mine"}`)
	write(home, "themes/ocean.json", `{}`)
	check("mcp")
	write(home, "settings.json", `{"experimental":{"mods":false}}`)
	check("")
}

func TestDoctorApprovalShellWords(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX shell")
	}
	home, repo := t.TempDir(), t.TempDir()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if err = os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	names := []string{"two words", "it's `id`", "x; touch 'marker' #", "$(touch marker)", "repo/one", "unicode λ"}
	servers := map[string]any{}
	for _, name := range names {
		servers[name] = map[string]any{"command": "/bin/true"}
	}
	data, err := json.Marshal(map[string]any{"mcpServers": servers})
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(filepath.Join(repo, ".mcp.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	run := func(line string) string {
		t.Helper()
		cmd := exec.Command("/bin/sh", "-c", `gx() { "$GX_TEST_EXE" -test.run=^TestAskProcess$ -- "$@"; }
`+line)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_TEST_EXE="+exe, "GX_HOME="+home, "GX_MODEL=fixture", "GX_PROVIDER=chat", "GX_API_KEY=fixture")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%q: %v %s", line, err, out)
		}
		return string(out)
	}
	report := run("gx doctor")
	count := 0
	for _, line := range strings.Split(report, "\n") {
		if fix, ok := strings.CutPrefix(strings.TrimSpace(line), "fix: "); ok && strings.HasPrefix(fix, "gx mcp approve ") {
			run(fix)
			count++
		}
	}
	if count != len(names) {
		t.Fatal(report)
	}
	if _, err = os.Stat(filepath.Join(repo, "marker")); !os.IsNotExist(err) {
		t.Fatal("shell interpreted a server name")
	}
	var inventory struct {
		Servers []struct{ Name, Status string }
	}
	if err = json.Unmarshal([]byte(run("gx mcp list --json")), &inventory); err != nil || len(inventory.Servers) != count {
		t.Fatal(inventory, err)
	}
	for _, s := range inventory.Servers {
		if s.Status != "not_started" {
			t.Fatal(s)
		}
	}
	run("gx mcp remove --project 'two words'")
	if strings.Contains(run("gx mcp list --json"), "two words") {
		t.Fatal("server was not removed")
	}
}

func TestDoctorHelp(t *testing.T) {
	for _, args := range [][]string{{"doctor", "--help"}, {"doctor", "-h"}, {"help", "doctor"}} {
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+t.TempDir())
		out, err := cmd.CombinedOutput()
		if err != nil || string(out) != doctorHelp+"\n" {
			t.Fatalf("%v: %v %s", args, err, out)
		}
	}
}
