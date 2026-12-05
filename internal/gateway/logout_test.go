package gateway

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestRetryVercelSignOutsAfterNewLogin(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_HOME", root)
	t.Setenv("GX_TEST_OAUTH_ISSUER_URL", "")
	ctx := context.Background()
	now := time.Now().Unix()
	active := deviceSession{Issuer: vercelIssuer, Client: "fixture", Access: "new-access", Refresh: "shared-refresh", Expires: now + 120}
	if err := saveDeviceLogin(ctx, active); err != nil {
		t.Fatal(err)
	}
	items := []pendingRevocation{
		{now - 31*86400, vercelIssuer, "fixture", "expired-access", "expired-refresh"},
		{now, vercelIssuer, "fixture", "earlier-access", "shared-refresh"},
		{now, vercelIssuer, "fixture", "other-access", "other-refresh"},
	}
	path := filepath.Join(root, RevocationsFile)
	if err := saveRevocations(path, items); err != nil {
		t.Fatal(err)
	}
	var calls []string
	failure := true
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	http.DefaultTransport = transportFunc(func(r *http.Request) (*http.Response, error) {
		body := ""
		code := 200
		switch r.URL.String() {
		case vercelIssuer + "/.well-known/openid-configuration":
			body = `{"issuer":"https://vercel.com","device_authorization_endpoint":"https://api.vercel.com/device","token_endpoint":"https://api.vercel.com/token","revocation_endpoint":"https://api.vercel.com/revoke"}`
		case "https://api.vercel.com/revoke":
			if err := r.ParseForm(); err != nil {
				t.Fatal(err)
			}
			calls = append(calls, r.Form.Get("token"))
			if failure {
				code = 503
			}
		default:
			t.Fatal("unexpected Vercel endpoint")
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	result, err := RetryVercelSignOuts(ctx)
	if err != nil || !result.RetryKept || !slices.Equal(calls, []string{"earlier-access"}) {
		t.Fatalf("first retry: %+v %v", result, err)
	}
	failure = false
	result, err = RetryVercelSignOuts(ctx)
	if err != nil || result.Unconfirmed || !slices.Equal(calls, []string{"earlier-access", "earlier-access", "other-refresh", "other-access"}) {
		t.Fatalf("second retry: %+v %v", result, err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("pending sign-outs still present")
	}
	if s, ok, err := savedLoginCredential(ctx, false); err != nil || !ok || s.Refresh != active.Refresh || s.Access != active.Access {
		t.Fatal("active login lost")
	}
}

func TestLogoutRejectsUntrustedRevocationEndpoint(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_HOME", root)
	t.Setenv("GX_TEST_OAUTH_ISSUER_URL", "")
	ctx := context.Background()
	if err := saveDeviceLogin(ctx, deviceSession{Issuer: vercelIssuer, Client: "fixture", Access: "local", Expires: time.Now().Unix() + 60}); err != nil {
		t.Fatal(err)
	}
	previous := http.DefaultTransport
	defer func() { http.DefaultTransport = previous }()
	http.DefaultTransport = transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != vercelIssuer+"/.well-known/openid-configuration" {
			t.Fatal("sent request to untrusted endpoint")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"issuer":"https://vercel.com","device_authorization_endpoint":"https://vercel.com/device","token_endpoint":"https://vercel.com/token","revocation_endpoint":"https://wrong.example/revoke"}`))}, nil
	})
	r, err := VercelLogout(ctx)
	if err != nil || !r.Deleted || !r.Unconfirmed || r.RetryKept {
		t.Fatal(r, err)
	}
	r, err = VercelLogout(ctx)
	if err != nil || r.Deleted || r.Unconfirmed || r.RetryKept {
		t.Fatal(r, err)
	}
}

func TestCancelledGrantRetainsOnlyUnusedTokens(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_HOME", root)
	active := deviceSession{Issuer: vercelIssuer, Client: "fixture", Access: "active", Refresh: "shared", Expires: time.Now().Unix() + 120}
	if err := saveDeviceLogin(context.Background(), active); err != nil {
		t.Fatal(err)
	}
	candidate := active
	candidate.Access = "discarded"
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := discardGrant(ctx, candidate); err != nil {
		t.Fatal(err)
	}
	items, err := readRevocations(filepath.Join(root, RevocationsFile))
	if err != nil || len(items) != 1 || items[0].Access != candidate.Access || items[0].Refresh != "" {
		t.Fatalf("expected only the discarded access token in the queue: %v", err)
	}
	login, err := readLogin(filepath.Join(root, LoginFile))
	if err != nil || login.Access != active.Access || login.Refresh != active.Refresh {
		t.Fatal("cancellation changed active credentials", err)
	}
}
