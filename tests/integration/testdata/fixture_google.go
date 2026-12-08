// Route the compiled terminal's subscription and Gemini requests to the local HTTP fixture.
package main

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
)

type providerFixtureTransport struct {
	host  string
	codex bool
	base  http.RoundTripper
}

func (t providerFixtureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	allowed := req.URL.Host == "generativelanguage.googleapis.com"
	if t.codex {
		allowed = req.URL.Host == "chatgpt.com" || req.URL.Host == "auth.openai.com"
	}
	if !allowed {
		return nil, fmt.Errorf("unexpected host in provider fixture: %s", req.URL.Host)
	}
	req = req.Clone(req.Context())
	req.URL.Scheme, req.URL.Host, req.Host = "http", t.host, t.host
	return t.base.RoundTrip(req)
}

func init() {
	raw := os.Getenv("GX_FIXTURE_CODEX_URL")
	codex := raw != ""
	if !codex && os.Getenv("GX_FIXTURE_GOOGLE") != "1" {
		return
	}
	if !codex {
		raw = os.Getenv("GX_BASE_URL")
	}
	endpoint, err := url.Parse(raw)
	if err != nil || endpoint.Hostname() != "127.0.0.1" {
		panic("provider fixture needs the loopback server")
	}
	http.DefaultTransport = providerFixtureTransport{endpoint.Host, codex, http.DefaultTransport}
}
