package gateway

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type shortBody struct{}

func (shortBody) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }
func TestCreditsRetriesCutOffBody(t *testing.T) {
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8123")
	t.Setenv("AI_GATEWAY_API_KEY", "other-key")
	t.Setenv("VERCEL_OIDC_TOKEN", "oidc-fixture")
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	calls := 0
	http.DefaultTransport = transportFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Header.Get("Authorization") != "Bearer oidc-fixture" {
			return nil, errors.New("missing OIDC")
		}
		var b io.Reader = shortBody{}
		if calls == 2 {
			b = strings.NewReader(`{"used":"2","balance":"1\nforged","plan":"demo\u001b","token_pass":{"remaining":"nan","resets_at":"line break"}}`)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(b)}, nil
	})
	c, err := FetchCredits(context.Background())
	if err != nil || calls != 2 || c.TokenPass == nil || c.TokenPass.Remaining != nil || c.TokenPass.ResetsAt != nil || c.Text("") != "balance=1\\x0aforged\nused=2\nplan=demo\\x1b" {
		t.Fatalf("%+v: %v", c, err)
	}
}
func TestCreditsRetriesCutOffHeadersOnce(t *testing.T) {
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	calls := 0
	http.DefaultTransport = transportFunc(func(*http.Request) (*http.Response, error) {
		calls++
		return nil, io.EOF
	})
	_, err := fetchCredits(context.Background(), "http://localhost:8123", "", "")
	if calls != 2 || err == nil || err.Error() != "unexpected response from gateway" {
		t.Fatalf("%d attempts: %v", calls, err)
	}
}
func TestGatewayOverride(t *testing.T) {
	for _, url := range []string{"http://[::1]:8080", "http://localhost:8080", "http://127.0.0.1:80"} {
		if got, err := gatewayOrigin(url); err != nil || got != url {
			t.Fatal(url, err)
		}
	}
	for _, url := range []string{"http://localhost", "http://localhost:999999", "http://user@localhost:80", "http://example.org:80", "http://::1:80", "https://localhost:80"} {
		if _, err := gatewayOrigin(url); err == nil {
			t.Fatal(url)
		}
	}
}
