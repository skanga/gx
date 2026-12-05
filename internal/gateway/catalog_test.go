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
