package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigSchemasAndEffort(t *testing.T) {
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
	for _, args := range [][]string{{"config", "schema", "--json"}, {"config", "list", "--project", "--json"}, {"config", "schema", "extra", "--json"}} {
		if raw := run(2, args...); !strings.Contains(raw, "InvalidConfigArgs") {
			t.Fatal(raw)
		}
	}
	if _, err := os.Stat(home); !os.IsNotExist(err) {
		t.Fatal("schema command wrote to profile", err)
	}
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
	root, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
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
