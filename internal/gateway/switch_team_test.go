package gateway

import (
	"context"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestSwitchTeamChecksBeforeSaving(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_HOME", root)
	t.Setenv("GX_TEST_OAUTH_ISSUER_URL", "")
	t.Setenv("GX_GATEWAY_BASE_URL", "http://127.0.0.1:3211")
	t.Setenv("VERCEL_OIDC_TOKEN", "environment-fixture")
	if err := os.WriteFile(filepath.Join(root, "settings.json"), []byte(`{"credential_source":"vercel_oidc_token"}`), 0600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	s := deviceSession{Issuer: vercelIssuer, Client: "fixture", Access: "saved", TeamID: "old", Expires: time.Now().Unix() + 600}
	if err := saveDeviceLogin(ctx, s); err != nil {
		t.Fatal(err)
	}
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	status := 403
	replace := false
	http.DefaultTransport = transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "Bearer saved" {
			t.Fatal("wrong credential")
		}
		code := 200
		var body string
		if r.URL.Path == "/v2/teams" {
			body = `{"teams":[{"id":"old","slug":"old"},{"id":"new","slug":"new"}]}`
		} else {
			if r.URL.Query().Get("teamId") == "" {
				t.Fatal("wrong team")
			}
			code = status
			body = `{"data":[{"id":"first"},{"id":"retained"}]}`
			if replace && r.URL.Query().Get("teamId") == "new" {
				if err := saveDeviceLogin(ctx, s); err != nil {
					t.Fatal(err)
				}
			}
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	list, err := LoadTeams(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := list.Apply(ctx, "new", "", false, nil); !errors.Is(err, CatalogError("AuthenticationRejected")) {
		t.Fatalf("rejected catalog: %v", err)
	}
	if LocalRequestAuth().Source != "Vercel OIDC" {
		t.Fatal("failed switch changed credential preference")
	}
	status, replace = 200, true
	list, err = LoadTeams(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := list.Apply(ctx, "new", "", false, nil); err == nil {
		t.Fatal("overwrote concurrent login")
	}
	replace = false
	list, err = LoadTeams(ctx)
	if err != nil {
		t.Fatal(err)
	}
	result, err := list.Apply(ctx, "new", "retained", false, nil)
	if err != nil || result.Model != "retained" {
		t.Fatal(result.Model, err)
	}
	if a := LocalRequestAuth(); a.Key != "saved" || a.Team != "new" {
		t.Fatal("saved team not activated")
	}
	if _, err := list.Apply(ctx, "new", "", false, nil); err == nil {
		t.Fatal("accepted stale team list")
	}
	// A missing saved session is still an exact login choice until logout.
	if err := os.Remove(filepath.Join(root, LoginFile)); err != nil {
		t.Fatal(err)
	}
	if auth := LocalRequestAuth(); auth.Key != "" {
		t.Fatal("lost login selected another credential")
	}
	if _, err := VercelLogout(ctx); err != nil {
		t.Fatal(err)
	}
	if auth := LocalRequestAuth(); auth.Source != "Vercel OIDC" {
		t.Fatal("logout did not restore automatic precedence")
	}
}
