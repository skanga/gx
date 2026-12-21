package main

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestConfigSingleDashArguments(t *testing.T) {
	root := t.TempDir()
	t.Setenv("GX_HOME", root)
	t.Setenv("GX_EFFORT", "")
	run := func(wantError bool, args ...string) string {
		t.Helper()
		var out strings.Builder
		err := configCommand(root, append([]string{"--json"}, args...), &out)
		if (err != nil) != wantError {
			t.Fatalf("%v: %v %s", args, err, out.String())
		}
		return out.String()
	}
	for _, tc := range []struct {
		args []string
		code string
	}{
		{[]string{"get", ""}, "InvalidConfigArgs"},
		{[]string{"unset", ""}, "InvalidConfigArgs"},
		{[]string{"set", "", "true"}, "InvalidConfigArgs"},
		{[]string{"set", "fast_mode", "-custom"}, "InvalidConfigValue"},
		{[]string{"set", "max_agent_steps", "-bad"}, "InvalidConfigValue"},
		{[]string{"get", "-key"}, "UnknownConfigSetting"},
		{[]string{"set", "effort", "--custom"}, "InvalidConfigArgs"},
	} {
		if got := run(true, tc.args...); !strings.Contains(got, tc.code) {
			t.Errorf("%v: %s", tc.args, got)
		}
	}
	for _, value := range []string{"-custom", "-1", "-"} {
		for _, args := range [][]string{{"set", "effort", value}, {"get", "effort"}} {
			if got := run(false, args...); !strings.Contains(got, `"value":"`+value+`"`) {
				t.Fatal(got)
			}
		}
	}
}

func TestConfigSchemasAndEffort(t *testing.T) {
	t.Setenv("GX_THEME", "")
	repo, home := t.TempDir(), filepath.Join(t.TempDir(), "profile")
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	run := func(code int, args ...string) string {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_HOME="+home, "GX_ASK_CHILD=1", "GX_PROVIDER=codex", "GX_MODEL=test-model", "GX_BASE_URL=http://fixture/v1", "GX_API_KEY=fixture", "GX_MODELS_FIXTURE=1")
		raw, _ := cmd.CombinedOutput()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code {
			t.Fatalf("%v: %v %s", args, cmd.ProcessState, raw)
		}
		return string(raw)
	}
	for _, key := range []string{"sound", "status_line", "skill_symlink_authorities"} {
		for _, args := range [][]string{{"config", "set", key, "{}", "--json"}, {"config", "unset", key, "--json"}} {
			if got := run(2, args...); !strings.Contains(got, "can't change "+key+" with gx config; ") || !strings.Contains(got, "RefusedConfigSetting") {
				t.Fatal(got)
			}
		}
	}
	for key, hint := range map[string]string{"theme": "$GX_HOME/themes", "effort": "use auto or an effort name such as high"} {
		if got := run(2, "config", "set", key, "invalid!", "--json"); !strings.Contains(got, "invalid value for "+key+": invalid!") || !strings.Contains(got, hint) {
			t.Fatal(got)
		}
	}
	for _, file := range []string{"gx.json", "settings.json"} {
		args := []string{"config", "schema"}
		if file == "gx.json" {
			args = append(args, "--project")
		}
		raw := run(0, args...)
		var schema struct {
			ID         string                     `json:"$id"`
			Props      map[string]json.RawMessage `json:"properties"`
			Additional *bool                      `json:"additionalProperties"`
		}
		if err := json.Unmarshal([]byte(raw), &schema); err != nil || !strings.HasSuffix(schema.ID, "/schemas/"+file) || schema.Additional == nil || *schema.Additional {
			t.Fatal(raw, err)
		}
		if file == "gx.json" && (schema.Props["context"] == nil || schema.Props["max_agent_steps"] == nil || schema.Props["workspaces"] != nil || schema.Props["effort"] != nil) {
			t.Fatal(raw)
		}
		if file == "settings.json" && (schema.Props["effort"] == nil || schema.Props["workspaces"] == nil) {
			t.Fatal(raw)
		}
	}
	for _, args := range [][]string{{"config", "schema", "--json"}, {"config", "list", "--project", "--json"}, {"config", "schema", "extra", "--json"},
		{"config", "set", "fast_mode", "true", "--show-origin", "--json"}, {"config", "unset", "fast_mode", "--workspace", "--show-origin", "--json"}} {
		if raw := run(2, args...); !strings.Contains(raw, "InvalidConfigArgs") {
			t.Fatal(raw)
		}
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatal("schema command wrote to profile", err)
	}
	if got := run(0, "config", "get", "first_call_tool_choice", "--json"); !strings.Contains(got, `"origin":"default"`) || !strings.Contains(got, `"value":"auto"`) {
		t.Fatal(got)
	}
	if err := os.MkdirAll(home, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(`{"first_call_tool_choice":" NONE "}`), 0600); err != nil {
		t.Fatal(err)
	}
	if got := run(0, "config", "get", "first_call_tool_choice", "--json"); !strings.Contains(got, `"value":"none"`) {
		t.Fatal(got)
	}
	if got := run(0, "config", "get", "first_call_tool_choice", "--global", "--json"); !strings.Contains(got, `"value":" NONE "`) {
		t.Fatal(got)
	}
	if got := run(2, "config", "set", "first_call_tool_choice", "none", "--json"); !strings.Contains(got, "RefusedConfigSetting") {
		t.Fatal(got)
	}
	{
		repoKey, _ := json.Marshal(repo)
		titleDoc := `{"session_titles":true,"workspaces":{` + string(repoKey) + `:{"session_titles":false,"theme":"light"},"other":{"session_titles":true}}}`
		settingsPath := filepath.Join(home, "settings.json")
		if err := os.WriteFile(settingsPath, []byte(titleDoc), 0600); err != nil {
			t.Fatal(err)
		}
		if out := run(0, "config", "get", "session_titles", "--json"); !strings.Contains(out, `"origin":"workspace"`) || !strings.Contains(out, `"value":false`) {
			t.Fatal(out)
		}
		// A failed backup must leave every workspace preference intact.
		backupDir := filepath.Join(home, "backups")
		if err := os.WriteFile(backupDir, []byte("occupied"), 0600); err != nil {
			t.Fatal(err)
		}
		run(1, "config", "set", "session_titles", "true")
		original, err := os.ReadFile(settingsPath)
		if err != nil || string(original) != titleDoc {
			t.Fatal(string(original), err)
		}
		if err := os.Remove(backupDir); err != nil {
			t.Fatal(err)
		}
		if out := run(0, "config", "set", "session_titles", "true", "--json"); !strings.Contains(out, `"changed":true`) {
			t.Fatal(out)
		}
		backup, err := os.ReadFile(filepath.Join(home, "backups", "settings.json.preference-migration.session_titles.json"))
		if err != nil || string(backup) != titleDoc {
			t.Fatal(string(backup), err)
		}
		docAfter, err := os.ReadFile(settingsPath)
		if err != nil || strings.Count(string(docAfter), "session_titles") != 1 || strings.Contains(string(docAfter), `"other"`) || !strings.Contains(string(docAfter), `"theme"`) {
			t.Fatal(string(docAfter), err)
		}
		run(1, "config", "get", "session_titles", "--workspace", "--json")
		run(0, "config", "unset", "session_titles")
	}
	{
		settings := filepath.Join(home, "settings.json")
		original, err := os.ReadFile(settings)
		if err != nil {
			t.Fatal(err)
		}
		doc := fmt.Sprintf(`{"provider":3,"models":{"codex":null},"credential_source":"unknown","theme":"dark","update_channel":42,"workspaces":{%q:{"theme":"light","update_channel":"dev"}}}`, repo)
		if err := os.WriteFile(settings, []byte(doc), 0600); err != nil {
			t.Fatal(err)
		}
		list := run(0, "config", "list", "--json")
		for _, value := range []string{`"key":"provider","value":3`, `"key":"models.codex","value":null`, `"key":"credential_source","value":"unknown"`} {
			if !strings.Contains(list, value) {
				t.Fatal(list)
			}
		}
		if got := run(0, "config", "get", "theme"); strings.TrimSpace(got) != "light" {
			t.Fatal(got)
		}
		if got := run(0, "config", "get", "update_channel", "--global"); strings.TrimSpace(got) != "42" {
			t.Fatal(got)
		}
		if got := run(0, "config", "get", "update_channel"); strings.TrimSpace(got) != buildChannel {
			t.Fatal(got)
		}
		run(0, "config", "set", "update_channel", "dev")
		backup, err := os.ReadFile(filepath.Join(home, "backups", "settings.json.preference-migration.update_channel.json"))
		if err != nil || string(backup) != doc {
			t.Fatal(string(backup), err)
		}
		run(1, "config", "get", "update_channel", "--workspace")
		run(0, "config", "set", "theme", "dark")
		run(1, "config", "get", "theme", "--workspace")
		if err := os.WriteFile(settings, original, 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, key := range []string{"max_agent_steps", "max_tool_result_bytes"} {
		run(0, "config", "set", key, "4_294_967_295")
		if got := run(2, "config", "set", key, "4294967296", "--json"); !strings.Contains(got, "InvalidConfigValue") {
			t.Fatal(got)
		}
		if got := run(2, "ask", "--config", key+"=4294967296", "hello"); !strings.Contains(got, "invalid value for "+key) {
			t.Fatal(got)
		}
		if got := run(0, "config", "get", key); strings.TrimSpace(got) != "4294967295" {
			t.Fatal(got)
		}
		run(0, "config", "unset", key)
	}
	for _, key := range []string{"sandbox_team", "sandbox_project"} {
		run(1, "config", "get", key)
		run(0, "config", "set", key, "--", "--Team.Name_3")
		for _, invalid := range []string{"", ".", "..", "team/project", "team name", "é", strings.Repeat("a", 101)} {
			if got := run(2, "config", "set", key, invalid, "--json"); !strings.Contains(got, "InvalidConfigValue") {
				t.Fatal(got)
			}
		}
		run(2, "config", "set", key, "other-team", "--workspace")
		if got := strings.TrimSpace(run(0, "config", "get", key, "--global")); got != "--Team.Name_3" {
			t.Fatal(got)
		}
		run(1, "config", "get", key, "--workspace")
		run(0, "config", "unset", key)
		run(1, "config", "get", key)
	}
	if got := run(0, "config", "get", "theme"); strings.TrimSpace(got) != "light" {
		t.Fatal(got)
	}
	if got := run(0, "config", "set", "theme", "OFF"); !strings.Contains(got, "off") {
		t.Fatal(got)
	}
	run(2, "config", "set", "theme", "absent")
	if got := run(0, "config", "get", "theme", "--global"); strings.TrimSpace(got) != "off" {
		t.Fatal(got)
	}
	run(0, "config", "unset", "theme")
	if got := strings.TrimSpace(run(0, "config", "get", "experimental.hooks")); got != "false" {
		t.Fatal(got)
	}
	for _, key := range []string{"experimental.mods", "experimental.google"} {
		if got := run(1, "config", "get", key, "--json"); !strings.Contains(got, "ConfigKeyNotSet") {
			t.Fatal(got)
		}
		run(0, "config", "set", key, "on")
		if got := run(0, "config", "get", key, "--json"); !strings.Contains(got, `"value":true`) || !strings.Contains(got, `"origin":"global"`) {
			t.Fatal(got)
		}
		if got := run(2, "config", "set", key, "maybe", "--json"); !strings.Contains(got, "InvalidConfigValue") {
			t.Fatal(got)
		}
		run(0, "config", "unset", key)
		if got := run(2, "ask", "--config", key+"=true", "hello"); !strings.Contains(got, "saved with gx config set") {
			t.Fatal(got)
		}
	}
	run(0, "config", "set", "experimental.mods", "true")
	run(0, "config", "set", "experimental.hooks", "on")
	if got := strings.TrimSpace(run(0, "config", "get", "experimental.hooks", "--global")); got != "true" {
		t.Fatal(got)
	}
	run(0, "config", "unset", "experimental.hooks")
	savedSettings, readErr := os.ReadFile(filepath.Join(home, "settings.json"))
	var saved struct{ Experimental map[string]bool }
	if readErr != nil || json.Unmarshal(savedSettings, &saved) != nil || len(saved.Experimental) != 1 || !saved.Experimental["mods"] {
		t.Fatalf("unexpected settings: %s %v", savedSettings, readErr)
	}
	settings := filepath.Join(home, "settings.json")
	original, err := os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	run(0, "config", "set", "experimental.monitor", "on")
	run(0, "config", "unset", "experimental.monitor")
	if got := run(2, "config", "set", "experimental.workspace_capture", "on", "--json"); !strings.Contains(got, "RefusedConfigSetting") {
		t.Fatal(got)
	}
	root, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	workspaceKey, err := json.Marshal(root)
	if err != nil {
		t.Fatal(err)
	}
	doc := fmt.Sprintf(`{"experimental":{"workspace_capture":"wrong","hooks":true},"workspaces":{%s:{"experimental":{"workspace_capture":true}}}}`, workspaceKey)
	if err := os.WriteFile(settings, []byte(doc), 0600); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(run(0, "config", "get", "experimental.workspace_capture", "--global")); got != "wrong" {
		t.Fatal(got)
	}
	if got := strings.TrimSpace(run(0, "config", "get", "experimental.hooks")); got != "false" {
		t.Fatal(got)
	}
	if got := strings.TrimSpace(run(0, "config", "get", "experimental.workspace_capture", "--workspace")); got != "true" {
		t.Fatal(got)
	}
	if got := strings.TrimSpace(run(0, "config", "get", "experimental")); got != "experimental.workspace_capture=true\nexperimental.hooks=false\nexperimental.monitor=false\nexperimental.sandbox_execution=false" {
		t.Fatal(got)
	}
	if err := os.WriteFile(settings, original, 0600); err != nil {
		t.Fatal(err)
	}
	const presetJSON = `{"effort":"high","fast_mode":false,"model":"fixture","provider":"CoDeX"}`
	if got := run(0, "config", "set", "shortcuts.ctrl+2", presetJSON); !strings.Contains(got, "set to "+presetJSON+" in ") {
		t.Fatal(got)
	}
	run(0, "config", "unset", "shortcuts.ctrl+2")
	run(0, "config", "set", "shortcuts.Alt+Ctrl+K", "/model")
	settingsPath := filepath.Join(home, "settings.json")
	before, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(run(0, "config", "get", "shortcuts.ctrl+ALT+k")); got != "/model" {
		t.Fatal(got)
	}
	run(1, "config", "set", "shortcuts.ctrl+alt+k", "/fast")
	for _, invalid := range []string{
		`{"provider":"gateway","provider":"codex","model":"fixture","effort":"high","fast_mode":true}`,
		`{"provider":"codex","model":"fixture","effort":"high","fast_mode":true,"fast\u005fmode":false}`,
		`{"provider":"codex","model":"fixture\ud800","effort":"high","fast_mode":true}`,
	} {
		run(2, "config", "set", "shortcuts.ctrl+2", invalid)
	}
	for _, c := range [][]string{{"ctrl+c", "/fast"}, {"q", "/model"}, {"ctrl++", "/permissions ask"}, {"up", `{"provider":"codex","model":"a","effort":"high"}`}} {
		run(2, "config", "set", "shortcuts."+c[0], c[1])
	}
	after, err := os.ReadFile(settingsPath)
	if err != nil || string(before) != string(after) {
		t.Fatal("rejected edit changed settings", err)
	}
	run(0, "config", "unset", "shortcuts.ctrl+alt+k")
	if raw := run(0, "config", "get", "effort"); strings.TrimSpace(raw) != "auto" {
		t.Fatal(raw)
	}
	run(0, "config", "set", "effort", "high")
	checkStatus := func(want string, args ...string) {
		t.Helper()
		raw := run(0, append(args, "status", "--json")...)
		var status struct{ Effort string }
		if err := json.Unmarshal([]byte(raw), &status); err != nil || status.Effort != want {
			t.Fatal(raw, err)
		}
	}
	checkStatus("high")
	ask := func(want string, args ...string) string {
		t.Helper()
		raw := run(0, append(append([]string{"ask", "--json"}, args...), "hello")...)
		var result askResult
		if err := json.Unmarshal([]byte(raw), &result); err != nil || result.Final != want {
			t.Fatal(raw, err)
		}
		return result.Session
	}
	id := ask("high")
	reset := fmt.Sprintf(`{"effort":"high","workspaces":{%q:{"effort":null}}}`, root)
	if err := os.WriteFile(settingsPath, []byte(reset), 0600); err != nil {
		t.Fatal(err)
	}
	checkStatus("auto")
	checkStatus("high", "--effort", "high")
	ask("default", "--no-save")
	ask("high", "--resume", id)
	if got := run(0, "config", "get", "effort", "--workspace"); got != "null\n" {
		t.Fatal(got)
	}
	if got := run(0, "config", "get", "effort", "--global"); got != "high\n" {
		t.Fatal(got)
	}
	if got := run(0, "config", "get", "effort", "--json"); !strings.Contains(got, `"value":"auto","origin":"default"`) {
		t.Fatal(got)
	}
	if got := run(0, "config", "list", "--workspace", "--json"); !strings.Contains(got, `"key":"effort","value":null`) {
		t.Fatal(got)
	}
	raw, err := json.Marshal(map[string]any{"effort": "high", "unrelated": "keep", "workspaces": map[string]any{root: map[string]string{"effort": "low"}}})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(home, "settings.json")
	if err := os.WriteFile(path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	checkStatus("low")
	checkStatus("high", "--effort", "high")
	ask("low", "--no-save")
	ask("default", "--no-save", "--effort", "auto")
	ask("high", "--resume", id)
	run(0, "config", "unset", "effort")
	if got := run(0, "config", "get", "effort", "--show-origin"); !strings.Contains(got, "workspace:") || !strings.HasSuffix(got, "\tlow\n") {
		t.Fatal(got)
	}
	if content, err := os.ReadFile(path); err != nil || !strings.Contains(string(content), "unrelated") {
		t.Fatal(err, string(content))
	}
}

func TestUnknownSettingsCLI(t *testing.T) {
	repo, home := t.TempDir(), t.TempDir()
	repo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	workspaceKey, _ := json.Marshal(repo)
	data := `{"efort":false,"unrecognized":{"child":1},"workspaces":{` + string(workspaceKey) + `:{"effrot":true},"other":{"efort":true}}}`
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".gx.json"), []byte(`{"max_agent_step":1}`), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, string) {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+home, "GX_PROVIDER=chat", "GX_MODEL=fixture", "GX_BASE_URL=https://configured.invalid", "GX_API_KEY=fixture")
		var stderr strings.Builder
		cmd.Stderr = &stderr
		raw, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v: %v %s %s", args, err, raw, stderr.String())
		}
		return string(raw), stderr.String()
	}
	raw, stderr := run("doctor", "--json")
	var report diagnosis
	if err := json.Unmarshal([]byte(raw), &report); err != nil || stderr != "" {
		t.Fatal(raw, stderr, err)
	}
	var warnings []string
	for _, c := range report.Checks {
		if c.Name == "config" && c.Status == "warn" {
			warnings = append(warnings, c.Detail)
		}
	}
	want := []string{
		"unknown setting efort in $GX_HOME/settings.json (did you mean effort?)",
		"unknown setting unrecognized in $GX_HOME/settings.json",
		"unknown setting effrot in $GX_HOME/settings.json for workspace " + repo + " (did you mean effort?)",
		"unknown setting efort in $GX_HOME/settings.json for workspace other (did you mean effort?)",
		"unknown setting max_agent_step in .gx.json (did you mean max_agent_steps?)",
	}
	if !slices.Equal(warnings, want) {
		t.Fatal(warnings)
	}
	for _, tc := range []struct {
		flag    string
		indexes []int
	}{{"", []int{0, 1, 2, 4}}, {"--global", []int{0, 1}}, {"--workspace", []int{2}}} {
		args := []string{"config", "list"}
		if tc.flag != "" {
			args = append(args, tc.flag)
		}
		raw, stderr = run(append(args, "--json")...)
		var list struct{ Unknown []unknownSetting }
		if err := json.Unmarshal([]byte(raw), &list); err != nil || stderr != "" || len(list.Unknown) != len(tc.indexes) {
			t.Fatal(raw, stderr, err)
		}
		_, stderr = run(args...)
		var lines []string
		for i, idx := range tc.indexes {
			if list.Unknown[i].String() != want[idx] {
				t.Fatal(list.Unknown)
			}
			lines = append(lines, "gx config: "+want[idx])
		}
		if stderr != strings.Join(lines, "\n")+"\n" {
			t.Fatal(stderr)
		}
	}
	if _, stderr = run("status", "--json"); stderr != "" {
		t.Fatal(stderr)
	}
	// Switch typos have a dotted key and a leaf-only JSON suggestion.
	settings := `{"fast_mode":false,"experimental":{"mods":true},"startup_scrollback":42,"workspaces":{` + string(workspaceKey) + `:{"prompt_history":{"enabld":false},"status_line":{"sesion":true},"sound":{"turn_ed":true},"maxxing_mode":{}}}}`
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".gx.json"), []byte(`{"trusted":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	raw, stderr = run("config", "list", "--json")
	var switches struct{ Unknown []unknownSetting }
	if err := json.Unmarshal([]byte(raw), &switches); err != nil || stderr != "" || len(switches.Unknown) != 3 {
		t.Fatal(raw, stderr, err)
	}
	for i, pair := range [][2]string{{"prompt_history.enabld", "enabled"}, {"status_line.sesion", "session"}, {"sound.turn_ed", "turn_end"}} {
		u := switches.Unknown[i]
		if u.Key != pair[0] || u.Suggestion == nil || *u.Suggestion != pair[1] || u.Workspace == nil || *u.Workspace != repo {
			t.Fatal(u)
		}
	}
	_, stderr = run("config", "list")
	if !strings.Contains(stderr, "did you mean sound.turn_end?") {
		t.Fatal(stderr)
	}
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	// The legacy project filename is supported when .gx.json is absent.
	for _, file := range []string{".gx.json", ".fx.json"} {
		if file == ".fx.json" {
			if err := os.Remove(filepath.Join(repo, ".gx.json")); err != nil {
				t.Fatal(err)
			}
		}
		project := `{"context":false,"effort":"high","permission_mode":"full-access","fast_mode":true,"model":"ignored","max_agent_steps":4}`
		if err := os.WriteFile(filepath.Join(repo, file), []byte(project), 0600); err != nil {
			t.Fatal(err)
		}
		keys := []string{"effort", "permission_mode", "fast_mode", "model"}
		var expected strings.Builder
		for _, key := range keys {
			fmt.Fprintln(&expected, "gx: config project: ignored_project_user_only_setting; key="+key)
		}
		for _, args := range [][]string{{"status", "--json"}, {"permissions", "--json"}, {"config", "get", "effort"}} {
			raw, stderr := run(args...)
			if stderr != expected.String() {
				t.Fatalf("%v stderr %q", args, stderr)
			}
			switch args[0] {
			case "config":
				if strings.TrimSpace(raw) != "auto" {
					t.Fatal(raw)
				}
			case "status":
				var status struct {
					Effort         string
					AgentStepLimit int `json:"agent_step_limit"`
				}
				if err := json.Unmarshal([]byte(raw), &status); err != nil || status.Effort != "auto" || status.AgentStepLimit != 4 {
					t.Fatal(raw, err)
				}
			case "permissions":
				var perms struct{ Mode string }
				if err := json.Unmarshal([]byte(raw), &perms); err != nil || perms.Mode == "full-access" {
					t.Fatal(raw, err)
				}
			}
		}
		raw, stderr := run("doctor", "--json")
		if err := json.Unmarshal([]byte(raw), &report); err != nil || stderr != "" {
			t.Fatal(raw, stderr, err)
		}
		var details []string
		for _, c := range report.Checks {
			if strings.HasPrefix(c.Detail, file+": ignored_project") {
				if c.Status != "warn" || c.Fix == "" {
					t.Fatal(c)
				}
				details = append(details, c.Detail)
			}
		}
		if len(details) != len(keys) {
			t.Fatal(details)
		}
		for i, key := range keys {
			if details[i] != file+": ignored_project_user_only_setting; key="+key {
				t.Fatal(details)
			}
		}
		raw, stderr = run("config", "list", "--json")
		var list struct{ Unknown []unknownSetting }
		if err := json.Unmarshal([]byte(raw), &list); err != nil || stderr != "" {
			t.Fatal(raw, stderr, err)
		}
		for _, issue := range list.Unknown {
			if issue.File == file {
				t.Fatal(issue)
			}
		}
		if _, stderr = run("config", "get", "effort", "--json"); stderr != "" {
			t.Fatal(stderr)
		}
	}

}

func TestInspectStoredConfig(t *testing.T) {
	repo, home := t.TempDir(), t.TempDir()
	if err := os.Mkdir(filepath.Join(repo, ".git"), 0700); err != nil {
		t.Fatal(err)
	}
	other := t.TempDir()
	raw := fmt.Sprintf(`{"permission":{"read":{"*":"deny","notes.txt":"allow"},"glob":"ask"},"workspaces":{%q:{"permission":{"read":{"*":"ask"}},"enableAllProjectMcpServers":false,"enabledMcpjsonServers":[],"additional_directories":[%q]},%q:{"permission":{"other":"deny"}}}}`, repo, other, other)
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	check := func(code int, want string, args ...string) {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--", "config"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_HOME="+home, "GX_ASK_CHILD=1")
		out, _ := cmd.CombinedOutput()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code || !strings.Contains(string(out), want) {
			t.Fatalf("%v: %v %s", args, cmd.ProcessState, out)
		}
	}
	check(0, "permission.read.*=ask\npermission.read.notes.txt=allow\npermission.glob=ask\n", "get", "permission")
	check(0, "deny\n", "get", "permission.read.*", "--global")
	check(0, "workspace:"+repo+"\task\n", "get", "permission.read.*", "--show-origin")
	check(0, "false\n", "get", "enableAllProjectMcpServers", "--workspace")
	check(0, "[]\n", "get", "enabledMcpjsonServers")
	directories, err := json.Marshal([]string{other})
	if err != nil {
		t.Fatal(err)
	}
	check(0, `"value":`+string(directories), "get", "additional_directories", "--json")
	check(1, "ConfigKeyNotSet", "get", "permission.other", "--json")
	check(2, "RefusedConfigSetting", "unset", "permission.read", "--json")
}

func TestConfigReadFailures(t *testing.T) {
	home, dir := t.TempDir(), t.TempDir()
	t.Setenv("GX_HOME", home)
	run := func(code int, args ...string) string {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--", "config"}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1")
		raw, _ := cmd.CombinedOutput()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code {
			t.Fatalf("%v: %v %s", args, cmd.ProcessState, raw)
		}
		return string(raw)
	}
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	project := filepath.Join(dir, ".gx.json")
	write(project, "42")
	settings := filepath.Join(home, "settings.json")
	for _, test := range []struct{ doc, code string }{
		{"{", "UnexpectedEndOfInput"}, {"1e", "UnexpectedEndOfInput"},
		{"01", "SyntaxError"}, {`"\ud800"`, "SyntaxError"},
		{`{"a":[{"b":1,"b":2}]}`, "DuplicateField"},
		{strings.Repeat(" ", 65537), "StreamTooLong"},
	} {
		write(settings, test.doc)
		var result struct{ Code, Error string }
		raw := run(1, "list", "--json")
		if json.Unmarshal([]byte(raw), &result) != nil || result.Code != test.code || !strings.HasPrefix(result.Error, "$GX_HOME/settings.json ") {
			t.Fatal(raw)
		}
	}
	if _, err := os.Stat(filepath.Join(home, "backups")); !os.IsNotExist(err) {
		t.Fatalf("config reads touched backups: %v", err)
	}
	write(settings, "[]")
	if raw := run(0, "get", "effort"); raw != "gx: config user: malformed_settings\ngx: config project: malformed_settings\nauto\n" {
		t.Fatal(raw)
	}
	write(project, "{")
	if raw := run(1, "get", "effort"); raw != "gx config: .gx.json isn't valid JSON\n" {
		t.Fatal(raw)
	}
	run(0, "list", "--workspace", "--json")
	run(0, "list", "--global", "--json")
}

func TestGroupedConfigAndHistoryMigration(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	raw := fmt.Sprintf(`{"status_line":{"workspace":true},"prompt_history":{"enabled":true},"workspaces":{%q:{"status_line":{"workspace":false,"session":true},"prompt_history":{"enabled":false}}}}`, dir)
	path := filepath.Join(home, "settings.json")
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--", "config"}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GX_HOME="+home, "GX_ASK_CHILD=1")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
		return string(out)
	}
	if got := run("get", "status_line"); got != "status_line.workspace=true\nstatus_line.session=true\nstatus_line.context=false\n" {
		t.Fatal(got)
	}
	if got := run("get", "status_line.workspace", "--workspace"); got != "false\n" {
		t.Fatal(got)
	}
	if got := run("get", "prompt_history"); got != "prompt_history.enabled=false\n" {
		t.Fatal(got)
	}
	run("set", "prompt_history.enabled", "true")
	if got := run("get", "prompt_history"); got != "prompt_history.enabled=true\n" {
		t.Fatal(got)
	}
	prev, err := os.ReadFile(filepath.Join(home, "backups", "settings.json.preference-migration.prompt_history_enabled.json"))
	if err != nil || string(prev) != raw {
		t.Fatalf("migration snapshot: %s %v", prev, err)
	}
	run("unset", "prompt_history.enabled")
	if err := os.WriteFile(filepath.Join(home, "prompt-history.enabled"), []byte("false\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if got := run("get", "prompt_history"); got != "prompt_history.enabled=false\n" {
		t.Fatal(got)
	}
	run("set", "prompt_history.enabled", "true")
	if _, err := os.Stat(filepath.Join(home, "prompt-history.enabled")); !os.IsNotExist(err) {
		t.Fatalf("legacy history preference: %v", err)
	}
}

func TestPlacementLookup(t *testing.T) {
	repo, home := t.TempDir(), t.TempDir()
	settings := filepath.Join(home, "settings.json")
	run := func(args ...string) []configEntry {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--", "config", "get", "tool_placement", "--json"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_HOME="+home, "GX_ASK_CHILD=1")
		out, err := cmd.CombinedOutput()
		var reply struct{ Entries []configEntry }
		if err != nil || json.Unmarshal(out, &reply) != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return reply.Entries
	}
	entries := run()
	names := strings.Fields("glob_files grep_files read_file write_file edit_file web_fetch web_search shell monitor install_skill subagent ask_user_question read_tool_result")
	if len(entries) != len(names) {
		t.Fatal(entries)
	}
	for i, name := range names {
		want := "direct"
		if name == "install_skill" {
			want = "toolbox"
		}
		if e := entries[i]; e.Key != "tool_placement."+name || e.Value != want || e.Origin != "default" {
			t.Fatal(e)
		}
	}
	if err := os.WriteFile(settings, []byte(fmt.Sprintf(`{"tool_placement":{"shell":"toolbox","web_fetch":"TOOLBOX"},"workspaces":{%q:{"tool_placement":{"vision":"toolbox","shell":"direct"}}}}`, repo)), 0600); err != nil {
		t.Fatal(err)
	}
	entries = run()
	if entries[0].Key != "tool_placement.shell" || entries[0].Value != "toolbox" || entries[0].Origin != "global" || entries[1].Value != "toolbox" || entries[1].Origin != "default" {
		t.Fatal(entries)
	}
	scoped := run("--workspace")
	if len(scoped) != 2 || scoped[0].Key != "tool_placement.vision" || scoped[1].Value != "direct" {
		t.Fatal(scoped)
	}
}

func TestConfigModelEnvironment(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	data := `{"provider":"grok","models":{"codex":"saved","grok":"other"}}`
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ provider, args, want string }{
		{"CODEX", "get provider --show-origin", "env:GX_PROVIDER\tcodex"},
		{"codex", "get models", "models.codex=selected\nmodels.grok=other"},
		{"codex", "get models.codex --global", "saved"},
		{"", "get models.grok --show-origin", "env:GX_MODEL\tselected"},
		{"local", "get models.local", "selected"},
	} {
		args := append([]string{"-test.run=^TestAskProcess$", "--", "config"}, strings.Fields(tc.args)...)
		cmd := exec.Command(os.Args[0], args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GX_HOME="+home, "GX_ASK_CHILD=1", "GX_MODEL= selected ", "GX_PROVIDER="+tc.provider)
		out, err := cmd.CombinedOutput()
		if err != nil || strings.TrimSpace(string(out)) != tc.want {
			t.Fatalf("%s: %v %q", tc.args, err, out)
		}
	}
}

func TestConfigProviderEntriesAndWorkspaceMetadata(t *testing.T) {
	dir, home := t.TempDir(), t.TempDir()
	data := fmt.Sprintf(`{"$schema":"editor-hint","providers":{"local":{"model":"old","protocol":"chat"}},"workspaces":{%q:{"providers":{"local":{"model":"new"}}},"other":{"providers":{"local":{"model":"other"}}}}}`, dir)
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(code int, args ...string) string {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--", "config"}, args...)...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GX_HOME="+home, "GX_ASK_CHILD=1")
		raw, _ := cmd.CombinedOutput()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code {
			t.Fatalf("%v: %v %s", args, cmd.ProcessState, raw)
		}
		return string(raw)
	}
	if got := run(0, "get", "providers"); got != "providers.local.protocol=chat\nproviders.local.model=new\n" {
		t.Fatal(got)
	}
	for _, key := range []string{"$schema", "workspaces", "workspaces.other"} {
		if got := run(1, "get", key, "--json"); !strings.Contains(got, "ConfigKeyNotSet") {
			t.Fatal(got)
		}
	}
	if got := run(2, "unset", "providers.local.model", "--json"); !strings.Contains(got, "RefusedConfigSetting") {
		t.Fatal(got)
	}
}

// fx rejects the affected settings layer. The other layer can still supply
// preferences, and config inspection continues to show what the user saved.
func TestRetiredSkillSetting(t *testing.T) {
	repo, home := t.TempDir(), t.TempDir()
	file := filepath.Join(home, "settings.json")
	run := func(code int, args ...string) string {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_HOME="+home, "GX_ASK_CHILD=1", "GX_DISABLE_KEYCHAIN=1")
		out, _ := cmd.CombinedOutput()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code {
			t.Fatalf("%v: %v %s", args, cmd.ProcessState, out)
		}
		return string(out)
	}
	write := func(global, local string) {
		t.Helper()
		doc := fmt.Sprintf(`{%s,"workspaces":{%q:{%s}}}`, global, repo, local)
		if err := os.WriteFile(file, []byte(doc), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const diagnostic = "retired_skill_match_fuzzy; remove skill_match_fuzzy"
	write(`"skill_match_fuzzy":null,"theme":"retired-theme","cache_warming":false`, `"session_titles":false`)
	for key, want := range map[string]string{"cache_warming": "true", "session_titles": "false", "skill_match_fuzzy": "null"} {
		out := run(0, "config", "get", key)
		if !strings.Contains(out, diagnostic) || !strings.HasSuffix(out, want+"\n") {
			t.Fatal(out)
		}
	}
	if out := run(0, "config", "get", "theme", "--global"); strings.TrimSpace(out) != "retired-theme" {
		t.Fatal(out)
	}
	if out := run(0, "config", "list", "--json"); !strings.Contains(out, "retired-theme") || !strings.Contains(out, `"unknown":[]`) {
		t.Fatal(out)
	}
	if out := run(2, "config", "unset", "skill_match_fuzzy", "--json"); !strings.Contains(out, "RefusedConfigSetting") {
		t.Fatal(out)
	}
	if out := run(1, "config", "set", "theme", "light", "--json"); !strings.Contains(out, "InvalidSettingsFormat") {
		t.Fatal(out)
	}
	write(`"cache_warming":false`, `"skill_match_fuzzy":false,"session_titles":false`)
	if out := run(0, "config", "set", "theme", "light", "--json"); !strings.Contains(out, `"changed":true`) {
		t.Fatal(out)
	}
	if out := run(0, "config", "get", "session_titles"); !strings.Contains(out, diagnostic) || !strings.HasSuffix(out, "true\n") {
		t.Fatal(out)
	}
	if out := run(0, "config", "get", "cache_warming"); !strings.HasSuffix(out, "false\n") {
		t.Fatal(out)
	}
	if out := run(1, "doctor", "--json"); !strings.Contains(out, "is ignored: "+diagnostic) {
		t.Fatal(out)
	}
	write(`"session_titles":false`, "")
	if err := os.WriteFile(filepath.Join(repo, ".gx.json"), []byte(`{"skill_match_fuzzy":true}`), 0600); err != nil {
		t.Fatal(err)
	}
	if out := run(0, "config", "get", "session_titles"); !strings.Contains(out, "ignored_project_user_only_setting; key=skill_match_fuzzy") || strings.Contains(out, diagnostic) || !strings.HasSuffix(out, "false\n") {
		t.Fatal(out)
	}
}

func TestInvalidShortcutInspectionAndRepair(t *testing.T) {
	repo, home := t.TempDir(), t.TempDir()
	settings := `{"theme":"light","shortcuts":{"ctrl+u":"/permissions ask","Alt+M":"/model","F8":{"provider":"codex","model":"sample","effort":"high","fast_mode":false}}}`
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(code int, args ...string) string {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--", "config"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_HOME="+home, "GX_ASK_CHILD=1", "GX_DISABLE_KEYCHAIN=1")
		out, _ := cmd.CombinedOutput()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code {
			t.Fatalf("%v: %v %s", args, cmd.ProcessState, out)
		}
		return string(out)
	}
	if out := run(0, "get", "theme"); !strings.Contains(out, "key=shortcuts.ctrl+u") || !strings.HasSuffix(out, "light\n") {
		t.Fatal(out)
	}
	if out := run(1, "get", "shortcuts.alt+m", "--json"); !strings.Contains(out, "ConfigKeyNotSet") {
		t.Fatal(out)
	}
	if out := run(0, "list", "--json"); !strings.Contains(out, "shortcuts.Alt+M") || !strings.Contains(out, "/permissions ask") {
		t.Fatal(out)
	}
	if out := run(0, "get", "shortcuts.f8", "--global"); out != "shortcuts.F8.provider=codex\nshortcuts.F8.model=sample\nshortcuts.F8.effort=high\nshortcuts.F8.fast_mode=false\n" {
		t.Fatal(out)
	}
	run(0, "unset", "shortcuts.ctrl+u")
	if out := run(0, "get", "shortcuts.alt+m"); out != "/model\n" {
		t.Fatal(out)
	}
}

func TestAgentProfileSettings(t *testing.T) {
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	run := func(args ...string) string {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_HOME="+home, "GX_ASK_CHILD=1", "GX_MAX_AGENT_STEPS=")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
		return string(out)
	}
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	contextFile := filepath.Join(home, "context.enabled")
	write(contextFile, "false\n")
	if got := run("config", "get", "context"); strings.TrimSpace(got) != "false" {
		t.Fatal(got)
	}
	if got := run("config", "set", "context", "true", "--json"); !strings.Contains(got, `"file":"$GX_HOME/settings.json"`) {
		t.Fatal(got)
	}
	if _, err := os.Lstat(contextFile); !os.IsNotExist(err) {
		t.Fatalf("legacy context file after migration: %v", err)
	}
	if got := run("config", "get", "context"); strings.TrimSpace(got) != "true" {
		t.Fatal(got)
	}
	legacy := filepath.Join(home, "max_agent_steps")
	write(legacy, "11\n")
	if got := run("config", "get", "max_agent_steps"); strings.TrimSpace(got) != "11" {
		t.Fatal(got)
	}
	path := filepath.Join(home, "settings.json")
	data, err := json.Marshal(map[string]any{"max_agent_steps": 5, "workspaces": map[string]any{repo: map[string]any{"max_agent_steps": 8, "max_tool_result_bytes": 4096}}})
	if err != nil {
		t.Fatal(err)
	}
	write(path, string(data))
	write(filepath.Join(repo, ".gx.json"), `{"max_agent_steps":3}`)
	for _, step := range []struct {
		args []string
		want string
	}{
		{[]string{"config", "get", "max_agent_steps", "--global", "--json"}, `"value":5`},
		{[]string{"config", "get", "max_agent_steps", "--workspace", "--json"}, `"value":8`},
		{[]string{"status", "--json"}, `"agent_step_limit":8`},
		{[]string{"config", "set", "max_agent_steps", "9", "--json"}, `"file":"$GX_HOME/settings.json"`},
		{[]string{"status", "--json"}, `"agent_step_limit":9`},
		{[]string{"config", "get", "max_tool_result_bytes", "--workspace", "--json"}, `"value":4096`},
	} {
		got := run(step.args...)
		if !strings.Contains(got, step.want) {
			t.Fatalf("%v: %s", step.args, got)
		}
	}
	if _, err := os.Lstat(legacy); !os.IsNotExist(err) {
		t.Fatalf("legacy file after migration: %v", err)
	}
	write(legacy, "12\n")
	run("config", "unset", "max_agent_steps")
	if got := run("config", "get", "max_agent_steps"); strings.TrimSpace(got) != "3" {
		t.Fatal(got)
	}
}

func TestMalformedWorkspacePreferences(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	repo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, string) {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_HOME="+home, "GX_ASK_CHILD=1", "GX_SOUND=", "GX_REVIEW_MODEL=", "GX_PROVIDER=chat", "GX_MODEL=test-model", "GX_API_KEY=fixture", "GX_MODELS_FIXTURE=1")
		var stderr strings.Builder
		cmd.Stderr = &stderr
		data, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v: %v %s", args, err, stderr.String())
		}
		return string(data), stderr.String()
	}
	for _, tc := range []struct{ key, global, malformed, want string }{
		{"first_call_tool_choice", `"none"`, "null", "none"},
		{"review_model", `"openai/test"`, "false", "openai/test"},
		{"ultrafast_mode", "true", `"wrong"`, "true"},
	} {
		data := fmt.Sprintf(`{%q:%s,"workspaces":{%q:{%q:%s}}}`, tc.key, tc.global, repo, tc.key, tc.malformed)
		if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if got, diag := run("config", "get", tc.key); got != tc.want+"\n" || !strings.Contains(diag, "malformed_settings") {
			t.Fatalf("%s: %q %q", tc.key, got, diag)
		}
	}
	for _, tc := range []struct{ fields, key, stored, diagnostic string }{
		{`"first_call_tool_choice":null`, "first_call_tool_choice", "null", "malformed_settings"},
		{`"review_model":false`, "review_model", "false", "malformed_settings"},
		{`"ultrafast_mode":"wrong"`, "ultrafast_mode", "wrong", "malformed_settings"},
		{`"context_limits":null`, "context_limits", "null", "invalid_context_limits"},
		{`"context_limits":{"skill_file_bytes":-1}`, "context_limits.skill_file_bytes", "-1", "invalid_context_limits"},
		{`"sound":{"max":"yes","turn_end":true}`, "sound.max", "yes", "malformed_settings"},
	} {
		data := fmt.Sprintf(`{"effort":"high","workspaces":{%q:{"effort":"low",%s}}}`, repo, tc.fields)
		if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		if got, diag := run("config", "get", tc.key, "--workspace"); got != tc.stored+"\n" || diag != "" {
			t.Fatalf("%s: %q %q", tc.key, got, diag)
		}
		if got, diag := run("config", "get", "effort"); got != "high\n" || !strings.Contains(diag, tc.diagnostic) {
			t.Fatalf("%s: %q %q", tc.key, got, diag)
		}
		if got, diag := run("status", "--json"); !strings.Contains(got, `"effort":"high"`) || !strings.Contains(diag, tc.diagnostic) {
			t.Fatalf("%s: %q %q", tc.key, got, diag)
		}
	}
}

func TestConfigListSourceOrder(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	t.Setenv("GX_HOME", home)
	repo, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	path, _ := json.Marshal(repo)
	settings := fmt.Sprintf(`{"status_line":{"workspace":false,"context":true},"workspaces":{%s:{"fast_mode":true,"effort":"low"}},"provider_strict":false,"effort":"high","fast_mode":false}`, path)
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".gx.json"), []byte(`{"max_tool_result_bytes":2222,"provider_strict":true,"max_agent_steps":32}`), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--", "config"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1")
		raw, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v: %v %s", args, err, raw)
		}
		return string(raw)
	}
	var result struct{ Entries []configEntry }
	if err := json.Unmarshal([]byte(run("list", "--json")), &result); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for _, e := range result.Entries {
		if e.Origin == "env" {
			continue
		}
		if e.Origin != "project" && e.File != "$GX_HOME/settings.json" {
			t.Errorf("%s from %q", e.Key, e.File)
		}
		keys = append(keys, e.Origin+"."+e.Key)
	}
	want := strings.Fields("project.max_tool_result_bytes project.provider_strict project.max_agent_steps global.status_line.workspace global.status_line.context global.provider_strict global.effort global.fast_mode workspace.fast_mode workspace.effort")
	if !slices.Equal(keys, want) {
		t.Errorf("got %v, want %v", keys, want)
	}
	for _, args := range [][]string{{"get", "effort", "--global", "--show-origin"}, {"set", "effort", "medium"}, {"unset", "provider_strict", "--json"}} {
		if got := run(args...); !strings.Contains(got, "$GX_HOME/settings.json") {
			t.Errorf("%v: %s", args, got)
		}
	}
}

func TestConfigEnvironmentOverrides(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(`{"ultrafast_mode":true,"sound":{"turn_end":false,"max":false,"attention_required":false}}`), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(value string, args ...string) []configEntry {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--", "config", "--json"}, args...)...)
		cmd.Dir = repo
		cmd.Env = slices.DeleteFunc(os.Environ(), func(s string) bool { return strings.HasPrefix(s, "GX_") })
		cmd.Env = append(cmd.Env, "GX_ASK_CHILD=1", "GX_HOME="+home, "GX_PROVIDER=codex", "GX_MODEL= gpt-test ", "GX_ULTRAFAST="+value, "GX_REVIEW_MODEL=review", "GX_PROVIDER_ORDER=a,b", "GX_PROVIDER_STRICT=true", "GX_PERMISSION_MODE=ask", "GX_MAX_AGENT_STEPS=12", "GX_AUTO_COMPACT_PERCENT=50", "GX_THEME=light", "GX_SOUND=max", "GX_AUTO_UPGRADE=false")
		raw, err := cmd.Output()
		if err != nil {
			t.Fatalf("%v: %v %s", args, err, raw)
		}
		var result struct{ Entries []configEntry }
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatal(err)
		}
		return result.Entries
	}
	for _, scope := range []string{"", "--global"} {
		args := []string{"get", "sound"}
		if scope != "" {
			args = append(args, scope)
		}
		rows := run("on", args...)
		want := []string{"sound.turn_end", "sound.max", "sound.attention_required"}
		if len(rows) != len(want) {
			t.Fatal(rows)
		}
		for i, e := range rows {
			if e.Key != want[i] || e.Value != (scope == "") {
				t.Errorf("sound %q: %+v", scope, rows)
			}
		}
	}
	var got []string
	for _, e := range run("off", "list") {
		if e.Origin == "env" {
			got = append(got, e.Key)
		}
	}
	want := strings.Fields("provider models.codex ultrafast_mode review_model provider_order provider_strict permission_mode max_agent_steps auto_compact_percent theme sound.turn_end sound.attention_required sound.max auto_upgrade")
	if !slices.Equal(got, want) {
		t.Errorf("environment entries %v, want %v", got, want)
	}
	for _, tc := range []struct {
		raw, origin string
		value       bool
		scope       string
	}{
		{"off", "env", false, ""}, {" YES ", "env", true, ""}, {"bad", "global", true, ""}, {"0", "global", true, "--global"},
	} {
		args := []string{"get", "ultrafast_mode"}
		if tc.scope != "" {
			args = append(args, tc.scope)
		}
		rows := run(tc.raw, args...)
		if len(rows) != 1 || rows[0].Origin != tc.origin || rows[0].Value != tc.value || tc.origin == "env" && rows[0].Variable != "GX_ULTRAFAST" {
			t.Errorf("%+v got %+v", tc, rows)
		}
	}
}

func TestConfigGetWithoutSelectedModel(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	for _, tc := range []struct {
		name, settings, model string
		defaults              bool
	}{
		{"codex", `"provider":"codex"`, "", false},
		{"run model", `"provider":"codex"`, "test", true},
		{"legacy selection", `"provider":"codex","codex_model":"test"`, "", true},
		{"grok", `"provider":"grok"`, "", false},
		{"google enabled", `"provider":"google","experimental":{"google":true}`, "", true},
		{"google disabled", `"provider":"google"`, "", false},
		{"missing connection", `"provider":"local","models":{"local":"test"}`, "", false},
		{"connection", `"provider":"local","providers":{"local":{"protocol":"openai-chat-completions","base_url":"https://example.invalid/v1","auth":{"type":"none"}}}`, "", false},
		{"connection with model", `"provider":"local","providers":{"local":{"protocol":"openai-chat-completions","base_url":"https://example.invalid/v1","auth":{"type":"none"}}},"models":{"local":"test"}`, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := "{" + tc.settings + `,"sound":{"turn_end":true}}`
			if err := os.WriteFile(filepath.Join(home, "settings.json"), []byte(settings), 0600); err != nil {
				t.Fatal(err)
			}
			for _, key := range []string{"sound", "sound.max"} {
				cmd := exec.Command(os.Args[0], "-test.run=^TestAskProcess$", "--", "config", "get", key, "--json")
				cmd.Dir = repo
				cmd.Env = slices.DeleteFunc(os.Environ(), func(s string) bool { return strings.HasPrefix(s, "GX_") })
				cmd.Env = append(cmd.Env, "GX_ASK_CHILD=1", "GX_HOME="+home, "GX_MODEL="+tc.model)
				raw, err := cmd.Output()
				var result struct {
					Entries []configEntry
					Code    string
				}
				if parseErr := json.Unmarshal(raw, &result); parseErr != nil {
					t.Fatalf("%v: %s", parseErr, raw)
				}
				if key == "sound.max" && !tc.defaults {
					if err == nil || result.Code != "ConfigKeyNotSet" {
						t.Fatal(string(raw))
					}
					continue
				}
				want := 1
				if key == "sound" && tc.defaults {
					want = 3
				}
				if err != nil || len(result.Entries) != want || key == "sound" && result.Entries[0].Value != true {
					t.Fatalf("%v: %s", err, raw)
				}
			}
		})
	}
}
