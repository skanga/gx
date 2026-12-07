package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestRefreshSharedLogin(t *testing.T) {
	ctx := context.Background()
	storage := t.TempDir()
	dir := filepath.Join(storage, "mcp-credentials")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "credentials-v3.json")
	s := Server{Name: "docs", Source: "profile", Status: "not_started", Transport: "http", endpoint: "https://resource.example/mcp"}
	original := `{"access":"old","refresh":"once","method":"client_secret_post","client_id":"test","client_secret":"fixture","resource":"https://resource.example/mcp","token_endpoint":"https://issuer.example/token","expires_at_ms":1,"scope":["a"]}`
	entry, _ := json.Marshal(credentialEntry{Name: s.Name, URL: s.endpoint, Credential: &original})
	seed, _ := json.Marshal(credentialDocument{Version: 2, Servers: []json.RawMessage{entry}})
	reset := func() {
		t.Helper()
		if err := os.WriteFile(path, seed, 0600); err != nil {
			t.Fatal(err)
		}
	}
	reset()
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	var calls atomic.Int32
	status, body := 200, `{"access_token":"new","refresh_token":"rotated","token_type":"Bearer","expires_in":40}`
	http.DefaultTransport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		calls.Add(1)
		if r.URL.String() != "https://issuer.example/token" || r.FormValue("grant_type") != "refresh_token" || r.FormValue("refresh_token") != "once" || r.FormValue("client_id") != "test" || r.FormValue("client_secret") != "fixture" || r.FormValue("resource") != s.endpoint {
			t.Error("incorrect refresh request")
		}
		return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	type result struct {
		token string
		err   error
	}
	replies := make(chan result, 2)
	start := make(chan struct{})
	for _, cwd := range []string{"first", "second"} {
		go func(cwd string) {
			<-start
			token, err := requestAccess(ctx, storage, cwd, s)
			replies <- result{token, err}
		}(cwd)
	}
	close(start)
	for range 2 {
		r := <-replies
		if r.err != nil || r.token != "new" {
			t.Fatal("failed to renew shared grant", r.err)
		}
	}
	grant, encoded := readGrant(ctx, storage, "third", s)
	if calls.Load() != 1 || grant.Refresh != "rotated" || grant.Skew == nil || *grant.Skew != 20000 || grant.Expires == nil || *grant.Expires <= time.Now().UnixMilli() || !strings.Contains(encoded, `"scope":["a"]`) {
		t.Fatal("rotated grant not persisted correctly")
	}
	reset()
	status, body = 429, `{"error":"invalid_grant"}`
	if _, err := requestAccess(ctx, storage, "first", s); err == nil {
		t.Fatal("accepted rate limit")
	}
	if _, encoded = readGrant(ctx, storage, "first", s); encoded != original {
		t.Fatal("temporary failure changed grant")
	}
	status = 400
	if _, err := requestAccess(ctx, storage, "first", s); !errors.Is(err, errRefreshRefused) {
		t.Fatal(err)
	}
	if _, encoded = readGrant(ctx, storage, "first", s); encoded != "" {
		t.Fatal("refused grant retained")
	}
	reset()
	status, body = 200, `{"access_token":"new","token_type":"Bearer"}`
	if _, err := requestAccess(ctx, storage, "first", s); err != nil {
		t.Fatal(err)
	}
	grant, _ = readGrant(ctx, storage, "first", s)
	if grant.Refresh != "once" || grant.Expires != nil {
		t.Fatal("nonrotating refresh lost grant or retained stale expiry")
	}
}

// Port fx's saved skew and expiry cases at both ends of the signed clock range.
func TestRefreshDueClockBounds(t *testing.T) {
	now := time.Now().UnixMilli()
	hour := time.Hour.Milliseconds()
	for _, tc := range []struct {
		expiry, skew int64
		due          bool
	}{
		{now + hour, math.MaxInt64, true}, {now + hour, math.MaxInt64 - 1, true},
		{math.MaxInt64, math.MaxInt64, true}, {0, math.MaxInt64, true},
		{math.MinInt64, math.MinInt64, true}, {math.MinInt64, -1, true}, {math.MinInt64, 0, true},
		{now + hour, math.MinInt64, false}, {now + hour, -1, false}, {now + hour, 30000, false},
		{now - hour, 30000, true}, {math.MaxInt64, 30000, false},
	} {
		c := savedGrant{Refresh: "fixture", Expires: &tc.expiry, Skew: &tc.skew}
		if got := c.refreshDue(); got != tc.due {
			t.Errorf("expiry %d skew %d: due=%v", tc.expiry, tc.skew, got)
		}
	}
}
