package mcp

import (
	"context"
	"encoding/json"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestEditorServerDirectCall(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip(err)
	}
	cwd, storage := t.TempDir(), t.TempDir()
	script, err := filepath.Abs("../../tests/integration/mcp_stdio.py")
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal([]any{map[string]any{"name": "fixture", "command": python, "args": []string{script}, "env": []map[string]string{{"name": "WIRE", "value": filepath.Join(storage, "wire")}, {"name": "MODE", "value": "modern"}, {"name": "EXPECTED_DIR", "value": cwd}, {"name": "EDITOR_LITERAL", "value": "${GX_LITERAL}"}}, "_meta": map[string]any{"fx": map[string]bool{"shared": false}}}})
	if err != nil {
		t.Fatal(err)
	}
	servers, err := ParseEditorServers(raw)
	if err != nil {
		t.Fatal(err)
	}
	if servers[0].env["EDITOR_LITERAL"] != "${GX_LITERAL}" {
		t.Fatal("expanded editor environment")
	}
	r := Runtime{EditorServers: servers}
	defer r.Close()
	ctx := context.Background()
	if _, err := r.Refresh(ctx, storage, cwd); err != nil {
		t.Fatal(err)
	}
	all := func(string) bool { return true }
	tools, notice := r.AdvertisedTools(all)
	if len(tools) != 2 || notice != "" {
		t.Fatal(tools, notice)
	}
	first, err := r.selectedSchema(r.Selected(r.aliases[tools[0].Name]))
	if err != nil {
		t.Fatal(err)
	}
	r.ResolveLimit = func(key string, fallback int) (int, string) {
		if key == "mcp_selected_schema_bytes" {
			return len(first) + 10, "test"
		}
		return fallback, "default"
	}
	tools, notice = r.AdvertisedTools(all)
	if len(tools) != 1 || tools[0].Name != "mcp_fixture_echo" || !strings.Contains(notice, "1 always-loaded MCP tool exceeded") {
		t.Fatal(tools, notice)
	}
	out, err := r.Run(ctx, "mcp_fixture_echo", `{"text":"hello","count":3,"items":["x",2]}`)
	if err != nil || !strings.Contains(out, "STDIO_ECHO_OK") {
		t.Fatal(out, err)
	}
}

func TestEditorServerValidation(t *testing.T) {
	for _, raw := range []string{`null`, `[{"name":"test","type":"http","url":"http://[localhost]:80","headers":[]}]`, `[{"name":"test","type":"http","url":"https://example.org","headers":[{"name":"X-Key","value":"a"},{"name":"x-key","value":"b"}]}]`, `[{"name":"test","type":"acp","serverId":"one"},{"name":"test","type":"acp","serverId":"two"}]`} {
		if _, err := ParseEditorServers([]byte(raw)); err == nil {
			t.Fatal(raw)
		}
	}
}

func TestEditorServerPreferences(t *testing.T) {
	for _, tc := range []struct {
		meta    string
		enabled bool
	}{
		{`{"fx":{"shared":false,"alwaysLoaded":false}}`, false},
		{`{"FX":{"shared":false,"alwaysLoaded":false}}`, true},
		{`{"fx":{"Shared":false,"AlwaysLoaded":false}}`, true},
		{`{"fx":{"shared":"false","alwaysLoaded":null}}`, true},
	} {
		servers, err := ParseEditorServers([]byte(`[{"name":"editor","type":"acp","serverId":"one","_meta":` + tc.meta + `}]`))
		if err != nil || servers[0].shared != tc.enabled || servers[0].alwaysLoaded != tc.enabled {
			t.Fatalf("preferences for %s: %v, %v", tc.meta, servers, err)
		}
	}
}

func TestDelegatedInventoryAcrossReloads(t *testing.T) {
	storage, cwd := t.TempDir(), t.TempDir()
	var inventory EditorInventory
	r := &Runtime{EditorInventory: &inventory}
	defer r.Close()
	replace := func(names ...string) {
		t.Helper()
		var raw []map[string]string
		for _, name := range names {
			raw = append(raw, map[string]string{"name": name, "type": "acp", "serverId": name})
		}
		data, _ := json.Marshal(raw)
		if len(names) == 0 {
			data = []byte("[]")
		}
		servers, err := ParseEditorServers(data)
		if err != nil {
			t.Fatal(err)
		}
		keys, err := SnapshotInventory(storage, cwd, servers, true)
		if err != nil {
			t.Fatal(err)
		}
		inventory.Replace(servers, true, keys)
	}
	begin := func() func() {
		t.Helper()
		end := r.BeginEditorWork()
		if _, err := r.Refresh(context.Background(), storage, cwd); err != nil {
			t.Fatal(err)
		}
		return end
	}
	replace()
	end := begin()
	replace("first")
	if err := r.RefreshEditor(); err != nil || r.HasServer("first") {
		t.Fatal("first server became visible during delegated turn", err)
	}
	end()
	end = begin()
	replace("first", "added")
	if err := r.RefreshEditor(); err != nil || !r.HasServer("first") || r.HasServer("added") {
		t.Fatal("running work lost its original server list", err)
	}
	if _, err := r.Target("mcp_first_echo"); err != nil {
		t.Fatal(err)
	}
	replace("added")
	replace("first", "added")
	check := func(subject string, err error) {
		t.Helper()
		if err == nil || err.Error() != subject+" is not available to this work: the session's MCP servers changed after it began. Work that starts later sees the current servers." {
			t.Fatalf("refusal for %s: %v", subject, err)
		}
	}
	_, err := r.Open("first")
	check("MCP server first", err)
	_, err = r.Open("mcp_first_echo")
	check("mcp_first_echo", err)
	found, err := r.Search("echo", "")
	if err != nil || found.State != "servers_changed" || found.Failure != "MCP search is not available to this work: the session's MCP servers changed after it began. Work that starts later sees the current servers." {
		t.Fatal(found, err)
	}
	end()
	end = begin()
	defer end()
	if _, err := r.Target("mcp_added_echo"); err != nil {
		t.Fatal(err)
	}
}

func TestEditorHTTPHeaderNames(t *testing.T) {
	for _, name := range []string{"X-Key", "X-Key", "İname", "X-É", "Host", "MCP-Param-Name"} {
		t.Run(name, func(t *testing.T) {
			raw := json.RawMessage(`[{"name":"fixture","type":"http","url":"https://example.org","headers":[{"name":"` + name + `","value":"literal"}]}]`)
			servers, err := ParseEditorServers(raw)
			if name == "X-Key" {
				if err != nil || len(servers) != 1 || servers[0].headers["x-key"] != "literal" {
					t.Fatalf("valid header not normalized: %v", err)
				}
			} else if err == nil || err.Error() != "MCP server headers must be valid unique name/value string entries" {
				t.Fatalf("invalid header returned %v", err)
			}
		})
	}
}
