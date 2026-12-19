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

func TestGatewayPickerHighlightsAndRetainsCatalog(t *testing.T) {
	ids := strings.Fields("openai/gpt-8-mini anthropic/claude-sonnet-9 google/gemini-4-hydrogen google/future openai/gpt-3 openai/gpt-4 openai/gpt-5 openai/gpt-6-codex google/gemini-4-carbon google/gemini-4-neon anthropic/claude-opus-5 anthropic/claude-fable-4 xai/grok-build-2 deepseek/deepseek-flash deepseek/deepseek-pro minimax/minimax-m3 zai/glm-6-fast zai/glm-5 openai/gpt-5")
	cat := Catalog{}
	for i, id := range ids {
		cat.Entries = append(cat.Entries, CatalogEntry{ID: id, released: int64(i + 1)})
	}
	cat.Entries[13].released = cat.Entries[14].released
	cat.Entries[14].Vision = true
	rows := cat.PickerEntries()
	var got []string
	for _, row := range rows {
		got = append(got, row.ID)
	}
	want := strings.Fields("anthropic/claude-fable-4 openai/gpt-5 xai/grok-build-2 anthropic/claude-opus-5 zai/glm-5 deepseek/deepseek-pro minimax/minimax-m3 deepseek/deepseek-flash google/gemini-4-neon google/gemini-4-carbon google/gemini-4-hydrogen openai/gpt-6-codex openai/gpt-8-mini anthropic/claude-sonnet-9 google/future openai/gpt-3 openai/gpt-4 zai/glm-6-fast")
	if !slices.Equal(got, want) || !rows[5].Vision || cat.Entries[0].ID != ids[0] {
		t.Fatalf("picker order or metadata changed: %+v", rows)
	}
}

func TestGatewaySourcePicksFeaturedOrSavedModel(t *testing.T) {
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8765")
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	http.DefaultTransport = transportFunc(func(req *http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"acme/tool","tags":["tool-use"]},{"id":"openai/gpt-5"}]}`))}, nil
	})
	for _, tc := range []struct{ saved, want string }{{"", "openai/gpt-5"}, {"missing", "openai/gpt-5"}, {"acme/tool", "acme/tool"}} {
		got, err := ModelForSource(context.Background(), "ai_gateway_api_key", tc.saved)
		if got != tc.want || err != nil {
			t.Fatalf("saved %q: got %q, %v; want %q", tc.saved, got, err, tc.want)
		}
	}
}

// Port of fx's full Gateway catalog highlight fixture.
func TestGatewayPickerProviderHighlights(t *testing.T) {
	entries, err := parseCatalog([]byte(`{"data":[
{"id":"anthropic/claude-opus-4.8","type":"language","released":50,"tags":["tool-use"]},
{"id":"anthropic/claude-opus-4.7","type":"language","released":40,"tags":["tool-use"]},
{"id":"anthropic/claude-opus-4.6","type":"language","released":30,"tags":["tool-use"]},
{"id":"anthropic/claude-opus-4.5","type":"language","released":20,"tags":["tool-use"]},
{"id":"anthropic/claude-sonnet-4.6","type":"language","released":60,"tags":["tool-use"]},
{"id":"alibaba/qwen3.7-max","type":"language","released":130,"tags":["tool-use"]},
{"id":"alibaba/qwen3.7-plus","type":"language","released":120,"tags":["tool-use"]},
{"id":"openai/gpt-5.5","type":"language","released":90,"tags":["tool-use"]},
{"id":"openai/gpt-5.5-pro","type":"language","released":90,"tags":["tool-use"]},
{"id":"openai/gpt-5.4","type":"language","released":85,"tags":["tool-use"]},
{"id":"openai/gpt-5.4-mini","type":"language","released":85,"tags":["tool-use"]},
{"id":"openai/gpt-5.3-codex","type":"language","released":80,"tags":["tool-use"]},
{"id":"openai/gpt-5.2-codex","type":"language","released":70,"tags":["tool-use"]},
{"id":"openai/gpt-5.2","type":"language","released":70,"tags":["tool-use"]},
{"id":"openai/o3","type":"language","released":110,"tags":["tool-use"]},
{"id":"openai/gpt-oss-120b","type":"language","released":100,"tags":["tool-use"]},
{"id":"xai/grok-build-0.1","type":"language","released":95,"tags":["tool-use"]},
{"id":"google/gemini-3.1-pro-preview","type":"language","released":120,"tags":["tool-use"]},
{"id":"zai/glm-5.2","type":"language","released":100,"tags":["tool-use"]},
{"id":"zai/glm-5.2-fast","type":"language","released":100,"tags":["tool-use"]},
{"id":"zai/glm-5.1","type":"language","released":90,"tags":["tool-use"]},
{"id":"zai/glm-5","type":"language","released":80,"tags":["tool-use"]},
{"id":"deepseek/deepseek-v4-test","type":"language","released":110,"tags":["tool-use"]},
{"id":"deepseek/deepseek-v4-flash","type":"language","released":110,"tags":["tool-use"]},
{"id":"deepseek/deepseek-v4-pro","type":"language","released":110,"tags":["tool-use"]},
{"id":"minimax/minimax-m3","type":"language","released":140,"tags":["tool-use"]},
{"id":"minimax/minimax-m2.7","type":"language","released":130,"tags":["tool-use"]}
]}`))
	if err != nil {
		t.Fatal(err)
	}
	rows := (Catalog{Entries: entries}).PickerEntries()
	want := strings.Fields("openai/gpt-5.5 xai/grok-build-0.1 anthropic/claude-opus-4.8 zai/glm-5.2 deepseek/deepseek-v4-pro minimax/minimax-m3 alibaba/qwen3.7-max alibaba/qwen3.7-plus anthropic/claude-opus-4.7 anthropic/claude-opus-4.6")
	if len(rows) != len(entries) {
		t.Fatalf("got %d of %d entries", len(rows), len(entries))
	}
	for i, id := range want {
		if rows[i].ID != id {
			t.Errorf("row %d: got %s, want %s", i, rows[i].ID, id)
		}
	}
	seen := map[string]bool{}
	for _, m := range rows {
		seen[m.ID] = true
	}
	for _, m := range entries {
		if !seen[m.ID] {
			t.Errorf("missing %s", m.ID)
		}
	}
}

// fx/src/core/images/image_route.zig treats document and image inputs separately.
func TestCatalogVisionRequiresVisionTag(t *testing.T) {
	entries, err := parseCatalog([]byte(`{"data":[
 {"id":"demo/docs","tags":["file-input"]},
 {"id":"demo/images","tags":["vision"]},
 {"id":"demo/both","tags":["vision","file-input"]},
 {"id":"demo/text","tags":["tool-use"]}
 ]}`))
	if err != nil || len(entries) != 4 {
		t.Fatal(entries, err)
	}
	for _, entry := range entries {
		want := entry.ID == "demo/images" || entry.ID == "demo/both"
		if entry.Vision != want {
			t.Errorf("%s vision = %v, want %v", entry.ID, entry.Vision, want)
		}
	}
}
