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
