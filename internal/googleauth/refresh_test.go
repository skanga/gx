package googleauth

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
	"testing"
	"time"
)

type refreshTransport func(*http.Request) (*http.Response, error)

func (f refreshTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func refreshFixture(t *testing.T) string {
	t.Helper()
	t.Setenv("GX_DISABLE_KEYCHAIN", "1")
	dir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, SessionFile)
	raw := make([]byte, 32)
	raw[31] = 1
	a := account{Subject: "sub", ClientID: "client", Email: "a@example.test", AccessToken: "old-access", RefreshToken: "old-refresh", AccessExpires: time.Now().Unix(), RefreshExpires: time.Now().Unix() + 86400, PrivateKey: base64.RawURLEncoding.EncodeToString(raw)}
	if err := writeRecord(context.Background(), path, sessionRecord{Version: 1, Active: a.Subject, Accounts: map[string]account{a.Subject: a}}); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestConcurrentRefreshRotatesOnce(t *testing.T) {
	path := refreshFixture(t)
	count := 0
	seen := map[string]bool{}
	client := &http.Client{Transport: refreshTransport(func(r *http.Request) (*http.Response, error) {
		count++
		if r.FormValue("grant_type") != "refresh_token" || r.FormValue("refresh_token") != "old-refresh" || r.FormValue("client_id") != "client" || r.FormValue("client_secret") != "secret" {
			t.Error("incorrect refresh form")
		}
		parts := strings.Split(r.Header.Get("DPoP"), ".")
		if len(parts) != 3 {
			return nil, errors.New("missing proof")
		}
		payload, _ := base64.RawURLEncoding.DecodeString(parts[1])
		var claims struct {
			JTI, Nonce string
			Iat        int64
		}
		if json.Unmarshal(payload, &claims) != nil || seen[claims.JTI] || len(claims.JTI) != 32 {
			t.Error("invalid proof identifier")
		}
		seen[claims.JTI] = true
		status := 400
		header := http.Header{}
		var body string
		switch count {
		case 1:
			header.Set("DPoP-Nonce", "challenge")
			body = `{"error":"use_dpop_nonce"}`
		case 2:
			header.Set("Date", "Mon, 02 Jan 2006 15:04:05 GMT")
			body = `{"error":"invalid_dpop_proof"}`
		case 3:
			if claims.Iat != 1136214245 {
				t.Error("clock retry ignored")
			}
			status = 200
			header.Set("DPoP-Nonce", "rotated")
			body = `{"access_token":"new-access","refresh_token":"new-refresh","refresh_token_expires_in":5000}`
		default:
			t.Error("redundant refresh")
		}
		if count > 1 && claims.Nonce != "challenge" {
			t.Error("lost challenge")
		}
		return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	var wg sync.WaitGroup
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			a, e := planAccess(context.Background(), path, client, "https://example.test/token", "secret", Access{})
			if e != nil || a.Token != "new-access" {
				t.Errorf("refresh failed: %v", e)
			}
		}()
	}
	wg.Wait()
	r, err := loadRecord(path)
	a := r.Accounts[r.Active]
	if err != nil || count != 3 || a.RefreshToken != "new-refresh" || a.DPoPNonce != "rotated" || a.RefreshExpires < time.Now().Unix()+4990 {
		t.Fatal("rotation was not saved")
	}
}

func TestFailedRefreshPreservesOrClearsAccount(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		clear  bool
	}{{400, `{"error":"invalid_grant"}`, true}, {400, `{"error":"unauthorized_client"}`, true}, {503, `{"error":"invalid_grant"}`, false}, {200, `{"access_token":"new","refresh_token":null}`, false}} {
		path := refreshFixture(t)
		c := &http.Client{Transport: refreshTransport(func(*http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: tc.status, Body: io.NopCloser(strings.NewReader(tc.body))}, nil
		})}
		_, err := planAccess(context.Background(), path, c, "https://example.test/token", "secret", Access{})
		if err == nil {
			t.Fatal("accepted invalid response")
		}
		r, e := loadRecord(path)
		if tc.clear {
			if !errors.Is(e, os.ErrNotExist) {
				t.Fatal("revocation retained")
			}
		} else if e != nil || r.Accounts[r.Active].AccessToken != "old-access" {
			t.Fatal("lost session")
		}
	}
}

func TestRefreshCallerCancellationSavesRotatedGrant(t *testing.T) {
	path := refreshFixture(t)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client := &http.Client{Transport: refreshTransport(func(r *http.Request) (*http.Response, error) {
		cancel()
		if r.Context().Err() != nil {
			t.Error("canceled an in-flight rotating grant")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"access_token":"rotated","refresh_token":"rotated-refresh"}`))}, nil
	})}
	_, err := planAccess(ctx, path, client, "https://example.test/token", "secret", Access{})
	if !errors.Is(err, context.Canceled) {
		t.Fatal("caller did not observe cancellation", err)
	}
	rec, e := loadRecord(path)
	if e != nil || rec.Accounts["sub"].RefreshToken != "rotated-refresh" {
		t.Fatal("rotation lost on cancel", e)
	}
}

func TestExpiredGrantAndChangedSubjectNeverSend(t *testing.T) {
	path := refreshFixture(t)
	ctx := context.Background()
	r, err := loadRecord(path)
	if err != nil {
		t.Fatal(err)
	}
	client := &http.Client{Transport: refreshTransport(func(*http.Request) (*http.Response, error) { t.Fatal("unexpected refresh"); return nil, nil })}
	a := r.Accounts[r.Active]
	a.AccessExpires = time.Now().Unix() + 3600
	for _, expired := range []bool{false, true} {
		rejected := Access{Subject: "other", Token: a.AccessToken}
		if expired {
			a.RefreshExpires = time.Now().Unix()
			rejected = Access{}
		}
		r.Accounts[r.Active] = a
		if err := writeRecord(ctx, path, r); err != nil {
			t.Fatal(err)
		}
		if _, err := planAccess(ctx, path, client, "https://example.test/token", "secret", rejected); !errors.Is(err, errSignIn) {
			t.Fatal("used expired or different account", err)
		}
	}
}

func TestRefreshChallengeIsBounded(t *testing.T) {
	for _, code := range []string{"use_dpop_nonce", "invalid_dpop_proof"} {
		path := refreshFixture(t)
		calls := 0
		client := &http.Client{Transport: refreshTransport(func(*http.Request) (*http.Response, error) {
			calls++
			if calls > 2 {
				t.Fatal("unbounded retry")
			}
			h := http.Header{}
			h.Set("DPoP-Nonce", "again")
			h.Set("Date", time.Now().UTC().Format(http.TimeFormat))
			return &http.Response{StatusCode: 400, Header: h, Body: io.NopCloser(strings.NewReader(`{"error":"` + code + `"}`))}, nil
		})}
		if _, err := planAccess(context.Background(), path, client, "https://example.test/token", "secret", Access{}); err == nil || calls != 2 {
			t.Fatal("unexpected challenge handling", calls, err)
		}
		if _, err := loadRecord(path); err != nil {
			t.Fatal(err)
		}
	}
}
