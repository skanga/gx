package mcp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"gx/internal/profile"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestHTTPStartupOwnership(t *testing.T) {
	for _, action := range []string{"use", "remove", "close"} {
		t.Run(action, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			defer cancel()
			storage, cwd := t.TempDir(), t.TempDir()
			config := filepath.Join(storage, "mcp.json")
			if err := os.WriteFile(config, []byte(`{"mcpServers":{"web":{"type":"http","url":"https://fixture.example/mcp"}}}`), 0600); err != nil {
				t.Fatal(err)
			}
			var count atomic.Int32
			started, resume := make(chan struct{}), make(chan struct{})
			old := http.DefaultTransport
			defer func() { http.DefaultTransport = old }()
			http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
				if count.Add(1) == 1 {
					close(started)
				}
				select {
				case <-req.Context().Done():
					return nil, req.Context().Err()
				case <-resume:
					return &http.Response{StatusCode: 401, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(""))}, nil
				}
			})
			r := Runtime{Completions: new(CompletionStatuses)}
			defer r.Close()
			updated := make(chan struct{}, 1)
			r.StartConfigured(ctx, storage, cwd, updated)
			select {
			case <-started:
			case <-ctx.Done():
				t.Fatal("startup never contacted server")
			}
			switch action {
			case "use":
				if _, err := r.Refresh(ctx, storage, cwd); err != nil {
					t.Fatal(err)
				}
				close(resume)
				if err := r.load(r.server("web")); !errors.Is(err, httpStatusError(401)) {
					t.Fatal(err)
				}
				if got := r.Completions.Attention(); got != "web needs login · /mcp" {
					t.Fatal(got)
				}
			case "remove":
				if err := os.WriteFile(config, []byte(`{"mcpServers":{}}`), 0600); err != nil {
					t.Fatal(err)
				}
				if _, err := r.Refresh(ctx, storage, cwd); err != nil {
					t.Fatal(err)
				}
				r.CollectStartup()
				if got := r.Completions.Attention(); got != "" {
					t.Fatal(got)
				}
			case "close":
				r.Close()
			}
			if count.Load() != 1 || len(r.starting) != 0 || len(r.connections) != 0 {
				t.Fatal("duplicate or abandoned startup")
			}
		})
	}
}

func TestRefreshRetrySchedule(t *testing.T) {
	var r Runtime
	s := Server{Name: "web"}
	var hash [32]byte
	for i, seconds := range []int{1, 2, 4, 8, 16, 30, 30, 0} {
		before := time.Now()
		r.recordStartupRetry(&s, errRefreshUnavailable, hash)
		after := time.Now()
		next := r.NextStartupRetry()
		if seconds == 0 {
			if !next.IsZero() || r.startupRetries[s.Name].status() != "failed" {
				t.Fatal("expected eighth failure to end retries")
			}
		} else {
			delay := time.Duration(seconds) * time.Second
			if next.Before(before.Add(delay)) || next.After(after.Add(delay)) {
				t.Fatalf("wrong delay after attempt %d", i+1)
			}
		}
	}
	hash[0]++
	r.recordStartupRetry(&s, errRefreshUnavailable, hash)
	if r.startupRetries[s.Name].attempts != 1 || r.NextStartupRetry().IsZero() {
		t.Fatal("new grant inherited the previous retry limit")
	}
}

// TestRetryServerProcess is a stdio server launched by TestStdioStartupRetry.
func TestRetryServerProcess(t *testing.T) {
	if os.Getenv("GX_RETRY_FIXTURE") != "1" {
		return
	}
	marker, err := os.OpenFile("started", os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0600)
	if err != nil {
		os.Exit(1)
	}
	marker.WriteString("x")
	marker.Close()
	scan := bufio.NewScanner(os.Stdin)
	for scan.Scan() {
		var req struct {
			ID     int
			Method string
		}
		if json.Unmarshal(scan.Bytes(), &req) != nil {
			os.Exit(1)
		}
		switch req.Method {
		case "server/discover":
			if _, err := os.Stat("recover"); err != nil {
				fmt.Printf("{\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"resultType\":\"complete\",\"supportedVersions\":[]}}\n", req.ID)
			} else {
				fmt.Printf("{\"jsonrpc\":\"2.0\",\"id\":%d,\"error\":{\"code\":-32601,\"message\":\"not found\"}}\n", req.ID)
			}
		case "initialize":
			fmt.Printf("{\"jsonrpc\":\"2.0\",\"id\":%d,\"result\":{\"protocolVersion\":\"2025-11-25\",\"capabilities\":{}}}\n", req.ID)
		}
	}
	os.Exit(0)
}

func TestStdioStartupRetry(t *testing.T) {
	for _, action := range []string{"recover", "reject", "fail"} {
		t.Run(action, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			storage, cwd := t.TempDir(), t.TempDir()
			cwd, err := filepath.EvalSymlinks(cwd)
			if err != nil {
				t.Fatal(err)
			}
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			data, err := json.Marshal(map[string]any{"mcpServers": map[string]any{"fixture": map[string]any{"command": exe, "args": []string{"-test.run=^TestRetryServerProcess$"}, "env": map[string]string{"GX_RETRY_FIXTURE": "1"}, "shared": false}}})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(cwd, ".mcp.json"), data, 0600); err != nil {
				t.Fatal(err)
			}
			names := []string{"fixture"}
			if err := profile.DecideMCP(storage, cwd, names, true); err != nil {
				t.Fatal(err)
			}
			r := Runtime{Completions: new(CompletionStatuses)}
			defer r.Close()
			if _, err := r.Refresh(ctx, storage, cwd); err != nil {
				t.Fatal(err)
			}
			s := r.server("fixture")
			if s == nil {
				t.Fatal("missing fixture")
			}
			for range 2 {
				d, err := r.inspect(ctx, *s)
				if err != nil || d.Status != "retrying" || d.Error == nil || !strings.Contains(*d.Error, "no MCP version") {
					t.Fatalf("inspect: %+v %v", d, err)
				}
			}
			retry := r.startupRetries["fixture"]
			if retry.attempts != 1 || r.NextStartupRetry().IsZero() {
				t.Fatalf("retry %+v", retry)
			}
			retry.next = time.Now().Add(-time.Second)
			r.startupRetries["fixture"] = retry
			switch action {
			case "reject":
				if err := profile.DecideMCP(storage, cwd, names, false); err != nil {
					t.Fatal(err)
				}
			case "recover":
				if err := os.WriteFile(filepath.Join(cwd, "recover"), nil, 0600); err != nil {
					t.Fatal(err)
				}
			}
			changed := make(chan struct{}, 1)
			r.RetryStartup(ctx, changed)
			want := "xx"
			if action == "reject" {
				want = "x"
				if len(r.starting) != 0 || len(r.startupRetries) != 0 {
					t.Fatal("retry after rejection")
				}
			} else {
				select {
				case <-changed:
					r.CollectStartup()
				case <-ctx.Done():
					t.Fatal("startup stalled")
				}
				if action == "recover" {
					if len(r.startupRetries) != 0 || r.display(*r.server("fixture")).Status != "ready" {
						t.Fatalf("did not recover: %v", r.failures)
					}
				} else if r.startupRetries["fixture"].attempts != 2 {
					t.Fatal("missing second retry")
				}
			}
			if got, err := os.ReadFile(filepath.Join(cwd, "started")); err != nil || string(got) != want {
				t.Fatalf("launches %q, want %q: %v", got, want, err)
			}
		})
	}
}
