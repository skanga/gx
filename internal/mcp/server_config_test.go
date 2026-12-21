package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServerConfigPolicy(t *testing.T) {
	for _, field := range []string{"startup_timeout_ms", "operation_timeout_ms", "restart_limit", "enabled", "shared", "required"} {
		for _, value := range []string{"null", "-1", "1.5", `"true"`, "4294967296"} {
			raw := fmt.Sprintf(`{"command":"echo","%s":%s}`, field, value)
			if _, err := decodeServer([]byte(raw)); err == nil || err.Error() != invalidField(field).Error() {
				t.Errorf("%s: %v", raw, err)
			}
		}
	}
	cfg, err := decodeServer([]byte(`{"command":["node","server.js"],"args":false,"environment":{"A":"used"},"env":{"B":"ignored"},"startup_timeout_ms":1,"operation_timeout_ms":4294967295,"restart_limit":255}`))
	if err != nil || cfg.Timeout != 1 || cfg.OperationTimeout != 4294967295 || cfg.RestartLimit != 255 || len(cfg.Args) != 2 || len(cfg.Env) != 1 || cfg.Env["A"] != "used" {
		t.Fatal(cfg, err)
	}
}

func TestServerRuntimeNotes(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "mcp.json"), []byte(`{"mcp":{"local":{"command":"never","required":true,"restart_limit":0},"remote":{"type":"http","url":"https://example.org","restart_limit":999}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".mcp.json"), []byte(`{"mcpServers":{"project":{"command":"never","required":true,"restart_limit":2}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	h := LocalHealth(home, repo)
	if len(h.Issues) != 0 || len(h.Servers) != 3 || !h.Servers[0].Required || h.Servers[2].Required {
		t.Fatal(h)
	}
	r := new(Runtime)
	defer r.Close()
	notes, err := r.Refresh(context.Background(), home, repo)
	if err != nil || len(notes) != 3 || !strings.Contains(notes[0], `'local' sets "required"`) || !strings.Contains(notes[1], `'local' sets "restart_limit"`) || !strings.Contains(notes[2], `'project' sets "restart_limit"`) {
		t.Fatal(notes, err)
	}
}

func TestServerIdentityWithoutEnv(t *testing.T) {
	raw := json.RawMessage(`{"command":"fixture"}`)
	budget := expansionLimit
	actual := Server{Source: "profile"}
	if err := loadServer(&actual, raw, false, false, &budget); err != nil {
		t.Fatal(err)
	}
	previous := Server{Source: "profile", argv: []string{"fixture"}, env: map[string]string{}}
	for _, s := range []*Server{&actual, &previous} {
		if err := s.setIdentity(raw); err != nil {
			t.Fatal(err)
		}
	}
	if actual.identity != previous.identity {
		t.Fatal("changed identity for a server without environment overrides")
	}
}
