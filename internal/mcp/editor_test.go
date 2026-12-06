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
