package gateway

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
)

func TestCatalogRetryUsesOnlyPublicAccess(t *testing.T) {
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8765")
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	for _, tc := range []struct {
		status int
		want   CatalogError
		public bool
	}{
		{401, "", true}, {403, "", true}, {302, "Unavailable", false}, {429, "RateLimited", false}, {503, "GatewayUnavailable", false},
	} {
		var auth []string
		http.DefaultTransport = transportFunc(func(req *http.Request) (*http.Response, error) {
			auth = append(auth, req.Header.Get("Authorization"))
			status := tc.status
			if len(auth) > 1 {
				status = 200
			}
			return &http.Response{StatusCode: status, Header: http.Header{"Location": {"http://localhost:8766/redirect"}}, Body: io.NopCloser(strings.NewReader(`{"data":[]}`))}, nil
		})
		catalog, err := FetchCatalog(context.Background())
		expected := []string{"Bearer fixture"}
		if tc.public {
			expected = append(expected, "")
			if err != nil || catalog.PublicNotice != "Your Gateway credential was rejected; using the public model catalog." {
				t.Fatal(tc.status, catalog, err)
			}
		} else if !errors.Is(err, tc.want) {
			t.Fatal(tc.status, err)
		}
		if !slices.Equal(auth, expected) {
			t.Fatalf("status %d: %v", tc.status, auth)
		}
	}
}
func TestGatewayCatalogOrder(t *testing.T) {
	raw := `{"data":[{"id":"google/gemma-4-31b-it","released":1},{"id":"google/gemini-4-neon"},{"id":"google/gemini-4-carbon"},{"id":"google/gemini-4-hydrogen"},{"id":"google/gemini-2.5-pro"},{"id":"minimax/minimax-m3","released":2},{"id":"openai/gpt-5.4-mini"},{"id":"acme/test-prover","released":3},{"id":"acme/test-photo3d","released":4},{"id":"acme/test-satellite","released":5},{"id":"acme/test-alphabeta","released":6},{"id":"acme/tool","tags":["TOOL-USE"]}]}`
	entries, err := parseCatalog([]byte(raw))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, m := range entries {
		got = append(got, m.ID)
	}
	want := strings.Fields("acme/tool google/gemini-4-neon google/gemini-4-carbon google/gemini-4-hydrogen google/gemini-2.5-pro google/gemma-4-31b-it acme/test-alphabeta acme/test-satellite acme/test-photo3d acme/test-prover minimax/minimax-m3 openai/gpt-5.4-mini")
	if !slices.Equal(got, want) {
		t.Fatalf("models: %v", got)
	}
}

func TestCatalogAfterExpiredLogin(t *testing.T) {
	const issuer = "http://localhost:8764"
	t.Setenv("GX_HOME", t.TempDir())
	t.Setenv("GX_TEST_OAUTH_ISSUER_URL", issuer)
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8765")
	t.Setenv("AI_GATEWAY_API_KEY", "")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	requests := 0
	http.DefaultTransport = transportFunc(func(req *http.Request) (*http.Response, error) {
		status := 200
		var body string
		switch req.URL.Path {
		case "/.well-known/openid-configuration":
			body = `{"issuer":"http://localhost:8764","device_authorization_endpoint":"http://localhost:8764/device","token_endpoint":"http://localhost:8764/token"}`
		case "/token":
			status, body = 400, `{"error":"invalid_grant"}`
		case "/coding-agent/v1/models":
			if req.Header.Get("Authorization") != "" || req.URL.RawQuery != "" {
				t.Fatal("public catalog request included credentials or team scope")
			}
			requests++
			body = `{"data":[{"id":"public/model"}]}`
		default:
			t.Fatal(req.URL.Path)
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	path, err := loginPath()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ refresh, notice string }{
		{"revoked", "Vercel sign-in refresh failed; using the public model catalog."},
		{"", "Vercel sign-in must refresh before team-private models can load."},
	} {
		login := deviceSession{ID: strings.Repeat("1", 32), Issuer: issuer, Client: "fixture", Access: "expired", Refresh: tc.refresh, TeamID: "team_private", Expires: 1}
		if err := writeLogin(path, login); err != nil {
			t.Fatal(err)
		}
		before := requests
		if _, err := FetchPrivateCatalog(context.Background()); !SignInRequired(err) || requests != before {
			t.Fatalf("private catalog: %v, requests %d", err, requests-before)
		}
		catalog, err := FetchCatalog(context.Background())
		if err != nil || catalog.PublicNotice != tc.notice || len(catalog.Entries) != 1 || catalog.Entries[0].ID != "public/model" || requests != before+1 {
			t.Fatalf("public catalog: %+v, %v", catalog, err)
		}
		if saved, err := readLogin(path); err != nil || saved != login {
			t.Fatal("saved login changed", err)
		}
	}
}

func TestCatalogRequiresTeamForSavedLogin(t *testing.T) {
	t.Setenv("GX_HOME", t.TempDir())
	t.Setenv("GX_TEST_OAUTH_ISSUER_URL", "")
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8765")
	t.Setenv("AI_GATEWAY_API_KEY", "")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	path, err := loginPath()
	if err != nil {
		t.Fatal(err)
	}
	login := deviceSession{ID: strings.Repeat("1", 32), Issuer: vercelIssuer, Client: "fixture", Access: "fixture", Expires: 1 << 40}
	if err := writeLogin(path, login); err != nil {
		t.Fatal(err)
	}
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	var calls int
	http.DefaultTransport = transportFunc(func(req *http.Request) (*http.Response, error) {
		calls++
		wantAuth := ""
		if login.TeamID != "" {
			wantAuth = "Bearer fixture"
		}
		if req.Header.Get("Authorization") != wantAuth || req.URL.Query().Get("teamId") != login.TeamID {
			t.Fatal("unexpected catalog request scope")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"data":[]}`))}, nil
	})
	ctx := context.Background()
	if _, err := FetchPrivateCatalog(ctx); !errors.Is(err, CatalogError("AuthenticationRejected")) || calls != 0 {
		t.Fatalf("private catalog without team: %v, calls %d", err, calls)
	}
	if cat, err := FetchCatalog(ctx); err != nil || cat.PublicNotice != "Choose a Vercel team to load its private models." || calls != 1 {
		t.Fatalf("public catalog: %+v, %v", cat, err)
	}
	login.TeamID = "team_selected"
	if err := writeLogin(path, login); err != nil {
		t.Fatal(err)
	}
	if cat, err := FetchPrivateCatalog(ctx); err != nil || cat.PublicNotice != "" || calls != 2 {
		t.Fatalf("selected team catalog: %+v, %v", cat, err)
	}
}
