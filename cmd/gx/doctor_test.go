package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"gx/internal/model"
	"gx/internal/session"
	"os"
	"os/exec"
	"path/filepath"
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
	active["broken"] = map[string]any{"command": filepath.Join(home, "missing")}
	write(filepath.Join(home, "mcp.json"), map[string]any{"mcp": active})
	d = check(1)
	if d.Failures != 1 {
		t.Fatal(d)
	}
	for _, s := range d.MCP.Servers {
		if s.Name == "broken" && s.Connection != "failed" {
			t.Fatal(s)
		}
	}
	text := run(1)
	for _, want := range []string{"ready ready, 1 tool", "gx mcp approve unapproved", "fix: gx mcp show broken", "1 failure"} {
		if !strings.Contains(text, want) {
			t.Fatal(text)
		}
	}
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
	if raw := run(2, "--jsno", "--json"); !strings.Contains(raw, "InvalidLocalSurfaceArgs") {
		t.Fatal(raw)
	}
}
