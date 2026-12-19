package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSavedAccessFollowsCredentialOnEachRequest(t *testing.T) {
	storage, cwd := t.TempDir(), t.TempDir()
	dir := filepath.Join(storage, "mcp-credentials")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	const endpoint = "https://docs.example/mcp"
	s := Server{Name: "docs", Source: "project", Status: "not_started", Transport: "http", endpoint: endpoint}
	c := openHTTP(context.Background(), &s)
	defer c.close()
	w := c.http
	w.storage, w.cwd = storage, cwd
	path := filepath.Join(dir, "credentials-v3.json")
	write := func(workspace, token, issuer string, expires *int64) {
		t.Helper()
		grant, err := json.Marshal(map[string]any{"resource": endpoint, "method": "none", "access": token, "token_endpoint": issuer, "client_id": "fixture", "expires_at_ms": expires})
		if err != nil {
			t.Fatal(err)
		}
		encoded := string(grant)
		entry, err := json.Marshal(credentialEntry{Name: s.Name, URL: endpoint, Workspace: workspace, Credential: &encoded})
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(credentialDocument{Version: 2, Servers: []json.RawMessage{entry}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want string) {
		t.Helper()
		req, err := w.newRequest(context.Background(), http.MethodPost, strings.NewReader("{}"))
		if err != nil {
			t.Fatal(err)
		}
		if req.Header.Get("Authorization") != want {
			t.Fatal("unexpected authorization header")
		}
	}
	issuer := "https://accounts.example/token"
	write(cwd, "initial", issuer, nil)
	check("Bearer initial")
	write(cwd, "replacement", issuer, nil)
	check("Bearer replacement")
	w.server.headers = map[string]string{"authorization": "Bearer configured"}
	check("Bearer configured")
	w.server.headers = nil
	write(cwd, "broken\r\nheader", issuer, nil)
	check("")
	write(cwd, "untrusted", "http://localhost/token", nil)
	check("")
	expired := int64(1)
	write(cwd, "expired", issuer, &expired)
	check("")
	write(cwd+"2", "another-project", issuer, nil)
	check("")
	write("", "profile", issuer, nil)
	check("")
	w.server.Source = "acp"
	check("")
	w.server.Source = "profile"
	check("Bearer profile")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	check("")
}

func TestOAuthEndpointScope(t *testing.T) {
	for _, tc := range []struct {
		url, server string
		allowed     bool
	}{
		{"https://accounts.example/token", "https://public.example/mcp", true},
		{"http://127.0.0.1/token", "http://localhost/mcp", true},
		{"http://127.0.0.1/token", "https://public.example/mcp", false},
		{"https://metadata.google.internal/token", "https://public.example/mcp", false},
		{"https://[::ffff:10.0.0.1]/revoke", "https://public.example/mcp", false},
		{"https://198.18.1.1/revoke", "https://public.example/mcp", false},
		{"https://10.0.0.1/revoke", "http://localhost/mcp", false},
	} {
		if got := oauthEndpointAllowed(tc.url, tc.server); got != tc.allowed {
			t.Errorf("endpoint %q for %q = %v", tc.url, tc.server, got)
		}
	}
}
