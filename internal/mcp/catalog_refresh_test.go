package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Exercise several refreshes in one session. list observes the published
// snapshot; show requests fresh pages and search continues to use old aliases.
func TestCatalogRefreshStatus(t *testing.T) {
	storage, cwd := t.TempDir(), t.TempDir()
	// A workspace opened through an alias shares its connection and completion
	// status with commands that use the resolved directory.
	alias := filepath.Join(t.TempDir(), "checkout")
	if err := os.Symlink(cwd, alias); err == nil {
		cwd = alias
	}
	if err := os.WriteFile(filepath.Join(storage, "mcp.json"), []byte(`{"mcpServers":{"web":{"type":"http","url":"http://localhost/mcp"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var completions CompletionStatuses
	r := Runtime{Completions: &completions}
	defer r.Close()
	if _, err := r.Refresh(ctx, storage, cwd); err != nil {
		t.Fatal(err)
	}
	s := r.server("web")
	c := openHTTP(ctx, s)
	c.catalog = *s
	c.modern = true
	c.version = modernVersion
	c.generation.Add(1)
	r.connections[s.Name] = c
	status, name := 200, "older"
	c.http.client.Transport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if status == 0 {
			return nil, errors.New("stream lost")
		}
		var msg struct {
			ID     int
			Method string
		}
		if err := json.NewDecoder(req.Body).Decode(&msg); err != nil {
			return nil, err
		}
		if msg.Method != "tools/list" {
			return nil, fmt.Errorf("unexpected request %s", msg.Method)
		}
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":%d,"result":{"tools":[{"name":%q,"inputSchema":{"type":"object"}}]}}`, msg.ID, name)
		return &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	command := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		if err := r.Command(ctx, storage, cwd, args, &out, io.Discard); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	check := func(statusLine, detail string) {
		t.Helper()
		show := command("show", "web")
		if !strings.Contains(show, "status     "+statusLine+"\n") || !strings.Contains(show, detail) {
			t.Fatal(show)
		}
		if rows := completions.Servers(storage, cwd, nil); len(rows) != 1 || rows[0].Description != statusLine {
			t.Fatalf("completion status: %v, want %s", rows, statusLine)
		}
		if list := command("list"); !strings.Contains(list, statusLine+"\n") {
			t.Fatal(list)
		}
	}
	status = 503
	check("ready, tool list unavailable (HTTP 503)", "tool list  unavailable: the server answered the list with HTTP 503, which is temporary")
	status = 200
	check("ready, 1 tool", "older")
	status = 429
	check("ready, 1 tool, newer list unavailable (HTTP 429)", "gx still uses the older list of 1 tool.")
	status = 0
	check("ready, 1 tool, newer list unavailable (HTTP 429)", "which is temporary")
	found, err := r.Search("older", "web")
	if err != nil || len(found.Matches) != 1 || found.Matches[0].Name != "mcp_web_older" {
		t.Fatalf("cached search: %+v, %v", found, err)
	}
	status = 403
	check("ready, 1 tool, newer list refused", "newer list refused: the server answered the list with HTTP 403")
	var shown Server
	if err := json.Unmarshal([]byte(command("show", "web", "--json")), &shown); err != nil || shown.Status != "ready" || shown.ToolsError == nil || len(shown.Tools) != 1 || shown.Tools[0].Name != "older" {
		t.Fatalf("stale JSON %+v, %v", shown, err)
	}
	status, name = 200, "latest"
	check("ready, 1 tool", "latest")
	var listed struct {
		Servers []Server
	}
	if err := json.Unmarshal([]byte(command("list", "--json")), &listed); err != nil || len(listed.Servers) != 1 {
		t.Fatalf("updated inventory: %+v, %v", listed, err)
	}
	current := listed.Servers[0]
	if current.ToolsError != nil || len(current.Tools) != 1 || current.Tools[0].Name != "latest" {
		t.Fatalf("updated tool catalog: %+v", current)
	}
}
