package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gx/internal/profile"
)

// Exercise the saved profile across real CLI launches, including a tool call
// that would run automatically in auto but needs approval in the saved mode.
func TestPermissionModeAcrossLaunches(t *testing.T) {
	repo, home := t.TempDir(), filepath.Join(t.TempDir(), "profile")
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	run := func(input, mode string, args ...string) (string, error) {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_PROVIDER=chat", "GX_BASE_URL=http://fixture", "GX_MODEL=fixture", "GX_HOME="+home, "GX_MODE="+mode)
		cmd.Stdin = strings.NewReader(input)
		raw, err := cmd.CombinedOutput()
		return string(raw), err
	}
	result := func(input, mode string, args ...string) string {
		t.Helper()
		out, err := run(input, mode, args...)
		if err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
		return out
	}
	check := func(mode, want string) {
		t.Helper()
		out := result("", mode, "permissions", "--json")
		var v struct {
			Mode, Kind    string
			Rules, Grants []string
		}
		if json.Unmarshal([]byte(out), &v) != nil || v.Kind != "permissions" || v.Mode != want || v.Grants == nil || v.Rules == nil {
			t.Fatal(out)
		}
	}
	check("", "auto")
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatal("inspection created profile", err)
	}
	result("/permissions full-access\n/quit\n", "")
	check("", "full-access")
	check("ask", "ask")
	result("/mode auto\n/quit\n", "")
	check("", "full-access")
	result("/permissions reset\n/quit\n", "")
	check("", "ask")
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("from fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if out, err := run("", "", "ask", "--no-save", "--json", "inspect file"); err == nil || !strings.Contains(out, "NonInteractivePermissionRequired") {
		t.Fatal(err, out)
	}
	if out := result("", "", "ask", "--auto", "--json", "--no-save", "inspect file"); !strings.Contains(out, "Verified.") {
		t.Fatal(out)
	}
	check("", "ask")
	result("/allowlist global add command pwd -*\n/allowlist workspace add tool read_file\n/quit\n", "")
	if out := result("", "", "permissions", "--json"); !strings.Contains(out, `"permission":"read"`) || strings.Contains(out, `"permission":"bash"`) {
		t.Fatal(out)
	}
	if out := result("", "", "ask", "--json", "--no-save", "inspect file"); !strings.Contains(out, "Verified.") {
		t.Fatal(out)
	}
	result("/allowlist remove tool read_file\n/quit\n", "")
	if out := result("", "", "permissions", "--json"); !strings.Contains(out, `"rules":[]`) {
		t.Fatal(out)
	}
	// Removing the last rule leaves an empty workspace override. Resetting
	// the last allow removes the override and exposes the global rules.
	result("/allowlist add command echo test\n/allowlist reset commands\n/quit\n", "")
	if out := result("", "", "permissions", "--json"); !strings.Contains(out, `"pattern":"pwd -*"`) {
		t.Fatal(out)
	}
	if out, err := run("", "", "ask", "--no-save", "--json", "inspect file"); err == nil || !strings.Contains(out, "NonInteractivePermissionRequired") {
		t.Fatal(err, out)
	}
	result("/allowlist global reset commands\n/quit\n", "")
	check("", "ask")

	result("/allowlist GLOBAL ADD url https://*.example.com/*\n/allowlist global add web-fetch-domain Example.COM.\n/allowlist global add web-fetch-domain [2001:db8::1]\n/allowlist global add web-fetch-domain *.invalid\n/allowlist global reset tools\n/quit\n", "")
	out := result("", "", "permissions", "--json")
	var saved struct{ Rules profile.PermissionRules }
	if err := json.Unmarshal([]byte(out), &saved); err != nil || len(saved.Rules) != 3 || saved.Rules.WebFetchDecision("domain:example.com") != "allow" || saved.Rules.WebFetchDecision("domain:[2001:db8::1]") != "allow" || saved.Rules.WebFetchDecision("domain:sub.example.com") != "" {
		t.Fatal(out, err)
	}
	result("/allowlist global remove web-fetch-domain DOMAIN.invalid\n/allowlist global remove web-fetch-domain EXAMPLE.com\n/allowlist global reset URL\n/quit\n", "")
	out = result("", "", "permissions", "--json")
	if err := json.Unmarshal([]byte(out), &saved); err != nil || len(saved.Rules) != 1 || saved.Rules[0].Pattern != "domain:[2001:db8::1]" {
		t.Fatal(out, err)
	}
	result("/allowlist global reset web-fetch-domains\n/quit\n", "")
	check("", "ask")

	canonical, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	settings, err := json.Marshal(map[string]any{"permission_mode": "auto", "workspaces": map[string]any{canonical: map[string]string{"permission_mode": "YoLo"}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "settings.json"), settings, 0600); err != nil {
		t.Fatal(err)
	}
	check("", "full-access")
	if out := result("", "", "config", "get", "permission_mode", "--json"); !strings.Contains(out, `"origin":"workspace"`) || !strings.Contains(out, `"value":"full-access"`) {
		t.Fatal(out)
	}
	if out := result("", "", "config", "get", "permission_mode", "--workspace", "--json"); !strings.Contains(out, `"value":"YoLo"`) {
		t.Fatal(out)
	}
	// Each launch directory selects its own workspace settings.
	repo = filepath.Join(repo, "nested")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	check("", "ask") // Saved gx global mode.
	if err := os.Remove(filepath.Join(home, profile.ModeFile)); err != nil {
		t.Fatal(err)
	}
	check("", "auto")
	if out := result("", "", "config", "get", "permission_mode", "--json"); !strings.Contains(out, `"origin":"global"`) {
		t.Fatal(out)
	}
	settings, err = json.Marshal(map[string]any{"permission_mode": "auto", "workspaces": map[string]any{
		canonical:                          map[string]string{"permission_mode": "YoLo"},
		filepath.Join(canonical, "nested"): map[string]string{"permission_mode": "ask"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "settings.json"), settings, 0600); err != nil {
		t.Fatal(err)
	}
	check("", "ask")
	if out, err := run("", "", "ask", "--json", "--no-save", "inspect file"); err == nil || !strings.Contains(out, "NonInteractivePermissionRequired") {
		t.Fatal(out, err)
	}
	t.Setenv("GX_PERMISSION_MODE", "ASK")
	check("", "ask")
	check("auto", "auto")
	t.Setenv("GX_PERMISSION_MODE", "")
	repo = t.TempDir()
	check("", "auto")

}

func TestPermissionInspectionUsesWorkspaceSettings(t *testing.T) {
	repo, home := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	repo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	path, _ := json.Marshal(repo)
	settings := `{"permission":{"read":"allow"},"workspaces":{` + string(path) + `:{"permission":{"bash":{"echo one":"allow","echo two":"allow"},"edit":"deny","web_fetch":{"domain:example.com":"allow","domain:*":"allow","bad":"ask"},"mcp_\u001btest":"allow"}}}}`
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(input string, args ...string) string {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_PROVIDER=chat", "GX_BASE_URL=http://fixture", "GX_MODEL=fixture", "GX_HOME="+home)
		cmd.Stdin = strings.NewReader(input)
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v: %s", args, err, out)
		}
		return string(out)
	}
	out := run("", "permissions", "--json")
	var snapshot struct{ Rules []profile.Rule }
	if err := json.Unmarshal([]byte(out), &snapshot); err != nil || len(snapshot.Rules) != 7 || snapshot.Rules[0].Pattern != "echo one" || snapshot.Rules[2].Action != "deny" || snapshot.Rules[6].Permission != "mcp_\x1btest" {
		t.Fatal(out, err)
	}
	out = run("", "permissions")
	if !strings.Contains(out, " - deny edit -> *") || !strings.Contains(out, `allow mcp_\x1btest -> *`) || strings.ContainsRune(out, 27) {
		t.Fatal(out)
	}
	out = run("/allowlist view effective\n/quit\n")
	for _, line := range []string{"effective persistent allow rules:", `mcp_\x1btest: *`, "commands:\n    echo one, echo two", "web-fetch domains:\n    domain:example.com", "global rules are shadowed by workspace settings", "ignored 2 malformed web_fetch rules"} {
		if !strings.Contains(out, line) {
			t.Fatalf("missing %q in %s", line, out)
		}
	}
	if strings.Contains(out, "edit:") || strings.Contains(out, "domain:*") {
		t.Fatal(out)
	}
	out = run("/allowlist view global\n/quit\n")
	if !strings.Contains(out, "read: workspace") || strings.Contains(out, "echo one") {
		t.Fatal(out)
	}
	out = run("/allowlist add command echo one\n/allowlist add command echo three\n/allowlist remove command echo two\n/allowlist reset web-fetch-domains\n/quit\n")
	for _, message := range []string{
		`* allowlist: added command: "echo three" (scope=workspace)`,
		`* allowlist: removed command: "echo two" (scope=workspace)`,
		`* allowlist: reset web-fetch-domains: removed 2 rules (scope=workspace)`,
	} {
		if !strings.Contains(out, message) {
			t.Fatalf("missing %q in %s", message, out)
		}
	}
	out = run("/allowlist global add url https://example.com/*\n/allowlist global remove url https://other.com/*\n/allowlist global reset urls\n/allowlist global reset urls\n/quit\n")
	for _, message := range []string{
		`added url: "https://example.com/*" (scope=global); global rules shadowed by workspace settings`,
		`no matching rule for url: "https://other.com/*" (scope=global)`,
		`reset urls: removed 1 rule (scope=global)`,
		`reset urls: removed 0 rules (scope=global)`,
	} {
		if !strings.Contains(out, message) {
			t.Fatalf("missing %q in %s", message, out)
		}
	}
	out = run("", "permissions", "--json")
	want := []profile.Rule{
		{Permission: "bash", Pattern: "echo one", Action: "allow"},
		{Permission: "bash", Pattern: "echo three", Action: "allow"},
		{Permission: "edit", Pattern: "*", Action: "deny"},
		{Permission: "web_fetch", Pattern: "bad", Action: "ask"},
		{Permission: "mcp_\x1btest", Pattern: "*", Action: "allow"},
	}
	if err := json.Unmarshal([]byte(out), &snapshot); err != nil || !slices.Equal(snapshot.Rules, want) {
		t.Fatal(out, err)
	}
	if _, err := os.Stat(filepath.Join(home, profile.RulesFile)); !os.IsNotExist(err) {
		t.Fatal("unexpected legacy allowlist", err)
	}
	root := repo
	repo = filepath.Join(repo, "nested")
	if err := os.Mkdir(repo, 0700); err != nil {
		t.Fatal(err)
	}
	out = run("", "permissions", "--json")
	if err := json.Unmarshal([]byte(out), &snapshot); err != nil || !slices.Equal(snapshot.Rules, []profile.Rule{{Permission: "read", Pattern: "*", Action: "allow"}}) {
		t.Fatal(out, err)
	}
	if err := os.WriteFile(filepath.Join(root, "sample.txt"), []byte("wrong workspace"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "sample.txt"), []byte("from fixture"), 0600); err != nil {
		t.Fatal(err)
	}
	if out := run("", "ask", "--ask", "--no-save", "inspect file"); !strings.Contains(out, "Verified.") {
		t.Fatal(out)
	}
	out = run("/allowlist add command pwd\n/allowlist view effective\n/quit\n")
	if !strings.Contains(out, "commands:\n    pwd") || strings.Contains(out, "echo three") {
		t.Fatal(out)
	}
	repo = root
	out = run("", "permissions", "--json")
	if err := json.Unmarshal([]byte(out), &snapshot); err != nil || !slices.Equal(snapshot.Rules, want) {
		t.Fatal(out, err)
	}

}

func TestPermissionInspectionArguments(t *testing.T) {
	for _, tc := range []struct {
		args           []string
		exit           int
		stdout, stderr string
	}{
		{[]string{"permissions", "--json", "--json", "--"}, 0, `"kind":"permissions"`, ""},
		{[]string{"permissions", "extra", "--help"}, 0, "/allowlist", ""},
		{[]string{"permissions", "--", "--json"}, 2, "", "usage: gx permissions"},
		{[]string{"--ask", "permissions", "--json"}, 2, "", "agent-run flags such as --permission-mode"},
		{[]string{"--fast", "--no-fast", "permissions"}, 2, "", "agent-run flags such as --no-fast"},
		{[]string{"permissions", "invalid", "--json"}, 2, `"code":"InvalidLocalSurfaceArgs"`, ""},
		{[]string{"status", "invalid", "--jsno", "--json"}, 2, `unknown flag --jsno (did you mean --json?)`, ""},
		{[]string{"doctor", "--json=1", "--json"}, 2, "--json doesn't take a value", ""},
	} {
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, tc.args...)...)
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+t.TempDir())
		var diag strings.Builder
		cmd.Stderr = &diag
		out, err := cmd.Output()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != tc.exit {
			t.Fatalf("%v: %v %q %q", tc.args, err, out, diag.String())
		}
		if tc.stdout == "" && len(out) != 0 || !strings.Contains(string(out), tc.stdout) || tc.stderr == "" && diag.Len() != 0 || !strings.Contains(diag.String(), tc.stderr) {
			t.Errorf("%v: stdout %q, stderr %q", tc.args, out, diag.String())
		}
	}
}
