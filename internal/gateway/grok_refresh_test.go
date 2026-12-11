package gateway

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func savedGrokTestSession(t *testing.T, token, account string) (string, grokSession) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "grok-auth.json")
	expires := time.Now().Add(time.Second).UnixMilli()
	s := grokSession{Version: 1, Token: token, Refresh: "test-refresh", Account: account, Expires: &expires}
	saveGrokFixture(t, path, s)
	return path, s
}
func saveGrokFixture(t *testing.T, path string, s grokSession) {
	t.Helper()
	data, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	if err := WritePrivateFile(path, data); err != nil {
		t.Fatal(err)
	}
}
func fakeGrokResponse(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

func TestGrokUsageRefreshAndAdoptTeam(t *testing.T) {
	team := func(id, sig string) string {
		return "a." + base64.RawURLEncoding.EncodeToString([]byte(`{"principal_type":"Team","principal_id":"`+id+`"}`)) + "." + sig
	}
	path, _ := savedGrokTestSession(t, team("demo", "old"), "demo")
	var refreshes, bills atomic.Int32
	orig := http.DefaultTransport
	defer func() { http.DefaultTransport = orig }()
	http.DefaultTransport = transportFunc(func(req *http.Request) (*http.Response, error) {
		switch req.URL.String() {
		case grokIssuer + "/oauth2/token":
			refreshes.Add(1)
			if req.Method != "POST" || req.FormValue("client_id") != grokClientID || req.FormValue("grant_type") != "refresh_token" || req.FormValue("refresh_token") != "test-refresh" || req.FormValue("principal_type") != "Team" || req.FormValue("principal_id") != "demo" {
				t.Error("wrong team refresh form")
			}
			return fakeGrokResponse(200, `{"access_token":"`+team("demo", "new")+`","expires_in":3600}`), nil
		case "https://cli-chat-proxy.grok.com/v1/billing?format=credits":
			bills.Add(1)
			if req.Header.Get("Authorization") != "Bearer "+team("demo", "new") {
				t.Error("used the old token")
			}
			return fakeGrokResponse(200, `{"config":null}`), nil
		case "https://cli-chat-proxy.grok.com/v1/settings":
			return fakeGrokResponse(200, "{}"), nil
		default:
			t.Errorf("unexpected request %s", req.URL.Path)
			return fakeGrokResponse(400, "{}"), nil
		}
	})
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			r := FetchGrokUsage(context.Background(), filepath.Dir(path), "month", nil)
			if r.Status != "ready" {
				t.Errorf("usage status %s", r.Status)
			}
		}()
	}
	wg.Wait()
	saved, err := readGrokSession(path)
	if err != nil || saved.Refresh != "test-refresh" || refreshes.Load() != 1 || bills.Load() != 3 {
		t.Fatal("did not adopt refreshed session", err, refreshes.Load(), bills.Load())
	}
}

func TestGrokRefreshFailureAndCancellation(t *testing.T) {
	for _, mode := range []string{"transient", "truncated", "revoked", "wrong-account", "invalid-rotation", "cancelled"} {
		t.Run(mode, func(t *testing.T) {
			path, _ := savedGrokTestSession(t, "old", "person")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			orig := http.DefaultTransport
			defer func() { http.DefaultTransport = orig }()
			http.DefaultTransport = transportFunc(func(r *http.Request) (*http.Response, error) {
				switch r.URL.Path {
				case "/oauth2/token":
					if r.FormValue("principal_type") != "" {
						t.Error("personal sign-in sent team fields")
					}
					switch mode {
					case "transient":
						return fakeGrokResponse(503, "{}"), nil
					case "truncated":
						return fakeGrokResponse(200, "{"), nil
					case "revoked":
						return fakeGrokResponse(400, `{"error":"invalid_grant"}`), nil
					case "invalid-rotation":
						return fakeGrokResponse(200, `{"access_token":"new","expires_in":3600,"refresh_token":null}`), nil
					case "cancelled":
						cancel()
					}
					return fakeGrokResponse(200, `{"access_token":"new","expires_in":3600,"refresh_token":"rotated"}`), nil
				case "/oauth2/userinfo":
					if r.Context().Err() != nil || r.Header.Get("Authorization") != "Bearer new" {
						t.Error("identity lookup after rotation was interrupted")
					}
					if mode == "wrong-account" {
						return fakeGrokResponse(200, `{"sub":"other"}`), nil
					}
					return fakeGrokResponse(200, `{"sub":"person"}`), nil
				}
				return fakeGrokResponse(500, "{}"), nil
			})
			if _, err := currentGrokSession(ctx, path); err == nil || mode == "cancelled" && !errors.Is(err, context.Canceled) {
				t.Fatal("unexpected refresh outcome", err)
			}
			saved, err := readGrokSession(path)
			switch mode {
			case "transient", "truncated":
				if err != nil || saved.Token != "old" {
					t.Fatal("lost live grant", err)
				}
			case "cancelled":
				if err != nil || saved.Refresh != "rotated" || saved.Token != "new" {
					t.Fatal("lost rotated grant", err)
				}
			default:
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatal("retained unusable grant", err)
				}
			}
		})
	}
}

func TestGrokUsageRetriesOnlyWithStoredReplacementForSameAccount(t *testing.T) {
	for _, account := range []string{"original", "different"} {
		t.Run(account, func(t *testing.T) {
			path, s := savedGrokTestSession(t, "first", "original")
			expiry := time.Now().Add(time.Hour).UnixMilli()
			s.Expires = &expiry
			saveGrokFixture(t, path, s)
			orig := http.DefaultTransport
			defer func() { http.DefaultTransport = orig }()
			bills := 0
			http.DefaultTransport = transportFunc(func(r *http.Request) (*http.Response, error) {
				if r.URL.Host != "cli-chat-proxy.grok.com" || r.Header.Get("x-userid") != "original" {
					t.Error("switched accounts or requested token rotation")
				}
				if r.URL.Path == "/v1/settings" {
					return fakeGrokResponse(200, "{}"), nil
				}
				bills++
				if bills == 1 {
					s.Token = "second"
					s.Account = account
					saveGrokFixture(t, path, s)
					return fakeGrokResponse(401, "{}"), nil
				}
				if r.Header.Get("Authorization") != "Bearer second" {
					t.Error("retried the rejected token")
				}
				return fakeGrokResponse(200, `{"config":null}`), nil
			})
			report := FetchGrokUsage(context.Background(), filepath.Dir(path), "today", nil)
			if account == "original" && (report.Status != "ready" || bills != 2) || account == "different" && (report.Status != "failed" || bills != 1) {
				t.Fatal(report.Status, bills)
			}
		})
	}
}

func TestGrokRejectedTokenUsesOnlyTheOriginalAccount(t *testing.T) {
	path, saved := savedGrokTestSession(t, "first", "person")
	expires := time.Now().Add(time.Hour).UnixMilli()
	saved.Expires = &expires
	saveGrokFixture(t, path, saved)
	t.Setenv("GX_HOME", filepath.Dir(path))
	var refreshes atomic.Int32
	orig := http.DefaultTransport
	defer func() { http.DefaultTransport = orig }()
	http.DefaultTransport = transportFunc(func(r *http.Request) (*http.Response, error) {
		switch r.URL.Path {
		case "/oauth2/token":
			refreshes.Add(1)
			return fakeGrokResponse(200, `{"access_token":"second","refresh_token":"rotated","expires_in":3600}`), nil
		case "/oauth2/userinfo":
			return fakeGrokResponse(200, `{"sub":"person"}`), nil
		}
		t.Errorf("unexpected call %s", r.URL.Path)
		return fakeGrokResponse(404, "{}"), nil
	})
	var wg sync.WaitGroup
	for range 3 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := GrokCredential(context.Background(), "first", "person")
			if err != nil || got.Token != "second" {
				t.Errorf("concurrent refresh: %v", err)
			}
		}()
	}
	wg.Wait()
	saved.Account, saved.Token = "other", "unrelated"
	expired := time.Now().Add(-time.Hour).UnixMilli()
	saved.Expires = &expired
	saveGrokFixture(t, path, saved)
	if _, err := GrokCredential(context.Background(), "second", "person"); !errors.Is(err, ErrGrokLoginRequired) {
		t.Fatalf("expected another login: %v", err)
	}
	if refreshes.Load() != 1 {
		t.Errorf("got %d token exchanges", refreshes.Load())
	}
	stored, err := readGrokSession(path)
	if err != nil || stored.Token != "unrelated" {
		t.Errorf("other login changed: %v", err)
	}
}
