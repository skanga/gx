package mcp

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gx/internal/profile"
)

func TestModServersAcrossRefresh(t *testing.T) {
	storage, repo := t.TempDir(), t.TempDir()
	ctx := context.Background()
	write := func(path string, data []byte) {
		t.Helper()
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(repo, filepath.Join(storage, "probe")); err != nil {
		t.Skip(err)
	}
	write(filepath.Join(storage, "settings.json"), []byte(`{"experimental":{"mods":true}}`))
	write(filepath.Join(storage, "mcp.json"), []byte(`{"mcp":{"profile":{"command":"overrides-mod"}}}`))
	write(filepath.Join(repo, ".mcp.json"), []byte(`{"mcpServers":{"echo":{"command":"project-command"},"needs_env":{"command":"unused"}}}`))
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip(err)
	}
	fixture, err := os.ReadFile("../../tests/integration/mcp_stdio.py")
	if err != nil {
		t.Fatal(err)
	}
	wire := filepath.Join(t.TempDir(), "wire")
	for _, name := range []string{"alpha", "beta"} {
		src := t.TempDir()
		entries := map[string]any{"shared-name": map[string]string{"command": "duplicate"}, "profile": map[string]string{"command": "shadowed"}}
		if name == "alpha" {
			entries["needs_env"] = map[string]any{"command": "node", "args": []string{"${GX_FIXTURE_ABSENT_VAR}"}}
			write(filepath.Join(src, "server.py"), fixture)
			entries["echo"] = map[string]any{"command": python, "args": []string{"server.py"}, "shared": false, "env": map[string]string{"EXPECTED_DIR": filepath.Join(storage, "mods", name), "MODE": "normal", "WIRE": wire}}
			entries["relative"] = map[string]string{"command": "bin/helper"}
		}
		data, err := json.Marshal(map[string]any{"name": name, "version": "1", "mcp": entries})
		if err != nil {
			t.Fatal(err)
		}
		write(filepath.Join(src, "mod.json"), data)
		if _, err := profile.InstallMod(ctx, storage, src, func(profile.ModShow) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	var r Runtime
	defer r.Close()
	notes, err := r.Refresh(ctx, storage, repo)
	if err != nil || r.HasServer("needs_env") || !slices.Contains(notes, "MCP server 'shared-name' is defined by multiple mods (alpha, beta), so neither loads.") || !strings.Contains(strings.Join(notes, " "), "requires environment variable 'GX_FIXTURE_ABSENT_VAR'") {
		t.Fatal(notes, err)
	}
	if r.server("profile").Source != "profile" || r.HasServer("shared-name") {
		t.Fatal(r.servers)
	}
	s := r.server("relative")
	if s == nil || s.Mod != "alpha" || s.argv[0] != filepath.Join(s.cwd, "bin", "helper") || !strings.Contains(s.cwd, ".store") {
		t.Fatal(s)
	}
	if _, _, err := r.Search("echo", "echo"); err != nil {
		t.Fatal(err)
	}
	result, err := r.Run(ctx, "mcp_echo_echo", `{"text":"hello","count":3,"items":["x",2]}`)
	if err != nil || !strings.Contains(result, "STDIO_ECHO_OK") {
		t.Fatal(result, err)
	}
	if err := profile.SetModEnabled(storage, "alpha", false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Refresh(ctx, storage, repo); err != nil {
		t.Fatal(err)
	}
	if r.KnownTool("mcp_echo_echo") || r.HasServer("relative") || r.server("echo").Status != "waiting_for_approval" || r.server("shared-name").Mod != "beta" {
		t.Fatal(r.servers)
	}
}
