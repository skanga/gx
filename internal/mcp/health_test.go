package mcp

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestDoctorDropsLateProbesBeforeStarting(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "mcp.json"), []byte(`{"mcp":{"late":{"command":"must-not-start"},"off":{"command":"unused","enabled":false}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".mcp.json"), []byte(`{"mcpServers":{"local":{"command":"unused"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		remaining time.Duration
		reason    string
	}{
		{500 * time.Millisecond, "too little of doctor's 5 s limit was left to start it"},
		{-time.Second, "doctor reached its 5 s limit before it could start the check"},
	} {
		ctx, cancel := context.WithTimeout(context.Background(), tc.remaining)
		count := -1
		h, rows := CheckHealthWithProgress(ctx, home, repo, 5*time.Second, func(n int) { count = n })
		cancel()
		if count != 1 || len(rows) != 2 || len(h.Servers) != 3 {
			t.Fatalf("pending=%d rows=%+v health=%+v", count, rows, h)
		}
		for _, row := range rows {
			i := 0
			for i < len(h.Servers) && !strings.HasPrefix(row.Detail, h.Servers[i].Name+" ") {
				i++
			}
			if i == len(h.Servers) || h.Servers[i].Name == "off" {
				t.Fatal(row)
			}
			if h.Servers[i].Name == "late" {
				if h.Servers[i].Connection != "timed_out" || row.Status != "fail" || !strings.Contains(row.Detail, tc.reason) || row.Fix != "gx mcp show late" {
					t.Fatal(row)
				}
			} else if row.Status != "warn" || h.Servers[i].Connection != "not_checked" {
				t.Fatal(row)
			}
		}
	}
}

func TestDoctorHTTPRecovery(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(home, "mcp.json"), []byte(`{"mcp":{"web":{"type":"http","url":"https://fixture.example/mcp"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	for _, tc := range []struct {
		code                         int
		challenge, auth, detail, fix string
	}{
		{401, "", "needs_login", "web needs sign-in", "gx mcp login web"},
		{403, "Bearer", "needs_login", "web needs sign-in", "gx mcp login web"},
		{403, "", "not_checked", "web failed: MCP server returned HTTP 403", "gx mcp show web"},
	} {
		http.DefaultTransport = roundTripFunc(func(*http.Request) (*http.Response, error) {
			h := make(http.Header)
			if tc.challenge != "" {
				h.Set("WWW-Authenticate", tc.challenge)
			}
			return &http.Response{StatusCode: tc.code, Header: h, Body: io.NopCloser(strings.NewReader("private"))}, nil
		})
		h, rows := CheckHealth(context.Background(), home, repo)
		if len(rows) != 1 || rows[0] != (Probe{"fail", tc.detail, tc.fix}) || h.Servers[0].Authentication != tc.auth || h.Servers[0].Connection != "failed" {
			t.Fatalf("%+v %+v", h, rows)
		}
	}
}

func TestConfiguredServerNames(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(repo, ".mcp.json"), []byte(`{"mcpServers":{"two words":{"command":"unused"},"bad\nname":{"command":"unused"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	servers, issues, err := Inventory(home, repo)
	if err != nil || len(servers) != 1 || len(issues) != 1 || servers[0].Name != "two words" {
		t.Fatal(servers, issues, err)
	}
	r := Runtime{servers: servers}
	owner, err := r.owner("mcp_two_words_ping")
	if err != nil || owner.Name != "two words" {
		t.Fatal(owner, err)
	}
	r.servers = append(r.servers, Server{Name: "two_words"})
	if _, err = r.owner("mcp_two_words_ping"); err == nil {
		t.Fatal("accepted ambiguous alias")
	}
	if err = Command(context.Background(), home, repo, []string{"add", "two words", "--", "unused"}, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "can't be a server name") {
		t.Fatal(err)
	}
}

func TestProfileKeyNotes(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	for _, tc := range []struct{ config, warning string }{
		{`{"mcp":{},"mcpServers":{"ignored":{}},"mcp_servers":{"b":{"command":"unused"}}}`, `the key "mcp_servers" looks like a misspelling of "mcp", so gx doesn't read it. Move its servers into "mcp", then delete "mcp_servers".`},
		{`{"servers":{"a":{"url":"unused"}}}`, `the key "servers" looks like a misspelling of "mcpServers", so gx doesn't read it. Move its servers into "mcpServers", then delete "servers".`},
		{`{"servers":{"a":{"description":"metadata"}}}`, ""},
	} {
		if err := os.WriteFile(filepath.Join(home, "mcp.json"), []byte(tc.config), 0600); err != nil {
			t.Fatal(err)
		}
		servers, issues, err := Inventory(home, repo)
		if err != nil || len(servers) != 0 || tc.warning == "" && len(issues) != 0 || tc.warning != "" && (len(issues) != 1 || issues[0] != "$GX_HOME/mcp.json: "+tc.warning) {
			t.Fatal(servers, issues, err)
		}
	}
	text, cut := boundedName(strings.Repeat("λ", 78) + "\x1b!")
	if !cut || text != strings.Repeat("λ", 78)+"..." {
		t.Fatal(text, cut)
	}
}
