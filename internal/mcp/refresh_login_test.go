package mcp

import (
	"context"
	"crypto/sha256"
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
			access, err := requestAccess(ctx, storage, cwd, s)
			replies <- result{access.token, err}
		}(cwd)
	}
	close(start)
	for range 2 {
		r := <-replies
		if r.err != nil || r.token != "new" {
			t.Fatal("failed to renew shared grant", r.err)
		}
	}
	grant, encoded, _ := readGrant(ctx, storage, "third", s)
	if calls.Load() != 1 || grant.Refresh != "rotated" || grant.Skew == nil || *grant.Skew != 20000 || grant.Expires == nil || *grant.Expires <= time.Now().UnixMilli() || !strings.Contains(encoded, `"scope":["a"]`) {
		t.Fatal("rotated grant not persisted correctly")
	}
	reset()
	status, body = 429, `{"error":"invalid_grant"}`
	if _, err := requestAccess(ctx, storage, "first", s); err == nil {
		t.Fatal("accepted rate limit")
	}
	if _, encoded, _ = readGrant(ctx, storage, "first", s); encoded != original {
		t.Fatal("temporary failure changed grant")
	}
	status = 400
	if _, err := requestAccess(ctx, storage, "first", s); !errors.Is(err, errRefreshRefused) {
		t.Fatal(err)
	}
	if _, encoded, _ = readGrant(ctx, storage, "first", s); encoded != "" {
		t.Fatal("refused grant retained")
	}
	reset()
	status, body = 200, `{"access_token":"new","token_type":"Bearer"}`
	if _, err := requestAccess(ctx, storage, "first", s); err != nil {
		t.Fatal(err)
	}
	grant, _, _ = readGrant(ctx, storage, "first", s)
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

func TestHTTPToolCallRecoversRejectedAccess(t *testing.T) {
	for _, tc := range []struct {
		name          string
		firstStatus   int
		wantRefreshes int
		wantRequests  int
		wantSaved     string
		wantLogin     bool
	}{
		{"rotated", 401, 1, 2, "new", false},
		{"another login", 401, 0, 2, "new", false},
		{"refresh refused", 401, 1, 1, "", true},
		{"retry refused", 401, 1, 2, "new", true},
		{"more scope", 403, 0, 1, "old", true},
		{"scope after concurrent login", 403, 0, 1, "new", true},
		{"configured header", 401, 0, 1, "old", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			storage := t.TempDir()
			s := Server{Name: "docs", Source: "profile", Status: "not_started", Transport: "http", endpoint: "https://resource.example/mcp"}
			save := func(access string) {
				t.Helper()
				encoded := `{"access":"` + access + `","refresh":"once","method":"none","client_id":"fixture","resource":"https://resource.example/mcp","token_endpoint":"https://issuer.example/token"}`
				if _, _, err := storedCredential(ctx, storage, "", s, &credentialEdit{replacement: &encoded}); err != nil {
					t.Fatal(err)
				}
			}
			save("old")
			_, sentGrant, _ := readGrant(ctx, storage, "", s)
			if tc.name == "configured header" {
				s.headers = map[string]string{"authorization": "Bearer old"}
			}
			conn := openHTTP(ctx, &s)
			defer conn.close()
			w := conn.http
			w.storage = storage
			var requests, refreshes int
			var original string
			previous := http.DefaultTransport
			defer func() { http.DefaultTransport = previous }()
			http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
				h := http.Header{"Content-Type": {"application/json"}}
				status, body := 200, `{"jsonrpc":"2.0","id":1,"result":{}}`
				if req.URL.Host == "issuer.example" {
					refreshes++
					if req.FormValue("refresh_token") != "once" {
						t.Fatal("unexpected refresh token")
					}
					body = `{"access_token":"new","refresh_token":"rotated","token_type":"Bearer"}`
					if tc.name == "refresh refused" {
						status, body = 400, `{"error":"invalid_grant"}`
					}
				} else {
					requests++
					data, err := io.ReadAll(req.Body)
					if err != nil || req.GetBody != nil || req.Header.Get("Mcp-Name") != "echo" {
						t.Fatal("tool call lost its request semantics")
					}
					if requests == 1 {
						original = string(data)
						if req.Header.Get("Authorization") != "Bearer old" {
							t.Fatal("wrong initial credential")
						}
						status = tc.firstStatus
						if status == 403 {
							h.Set("WWW-Authenticate", `Bearer error="insufficient_scope"`)
						}
						if tc.name == "another login" || tc.name == "scope after concurrent login" {
							save("new")
						}
					} else {
						if req.Header.Get("Authorization") != "Bearer new" || string(data) != original {
							t.Fatal("unexpected replay")
						}
						if tc.name == "retry refused" {
							status = 401
						}
					}
				}
				return &http.Response{StatusCode: status, Header: h, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			_, err := w.exchange(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": "echo", "arguments": json.RawMessage(`{}`)}}, true)
			if (err != nil) != tc.wantLogin || needsHTTPLogin(err) != tc.wantLogin || requests != tc.wantRequests || refreshes != tc.wantRefreshes {
				t.Fatalf("err=%v requests=%d refreshes=%d", err, requests, refreshes)
			}
			if tc.firstStatus == 403 {
				var challenge grantChallenge
				if !errors.As(err, &challenge) || challenge.credentialHash != sha256.Sum256([]byte(sentGrant)) {
					t.Fatal("scope challenge did not identify the credential actually sent")
				}
			}
			s.headers = nil
			grant, _, _ := readGrant(ctx, storage, "", s)
			if grant.Access != tc.wantSaved || tc.wantRefreshes == 1 && grant.Access == "new" && grant.Refresh != "rotated" {
				t.Fatal("incorrect saved grant")
			}
		})
	}
}
