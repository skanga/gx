package mcp

import (
	"context"
	"errors"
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
		r.recordRefreshRetry(&s, hash)
		after := time.Now()
		next := r.NextHTTPRetry()
		if seconds == 0 {
			if !next.IsZero() || r.refreshRetries[s.Name].status() != "failed" {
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
	r.recordRefreshRetry(&s, hash)
	if r.refreshRetries[s.Name].attempts != 1 || r.NextHTTPRetry().IsZero() {
		t.Fatal("new grant inherited the previous retry limit")
	}
}
