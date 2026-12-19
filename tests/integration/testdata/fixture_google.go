// Route the compiled terminal's subscription and Gemini requests to the local HTTP fixture.
package main

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
)

type providerFixtureTransport struct {
	host     string
	provider string
	base     http.RoundTripper
}

func (t providerFixtureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	allowed := req.URL.Host == "generativelanguage.googleapis.com"
	switch t.provider {
	case "grok":
		allowed = req.URL.Host == "auth.x.ai" || req.URL.Host == "cli-chat-proxy.grok.com" || req.URL.Host == "api.x.ai"
	case "codex":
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
	provider := os.Getenv("GX_PROVIDER")
	raw := os.Getenv("GX_FIXTURE_SUBSCRIPTION_URL")
	if raw == "" {
		if os.Getenv("GX_FIXTURE_GOOGLE") != "1" {
			return
		}
		provider = "google"
		raw = os.Getenv("GX_BASE_URL")
	}
	endpoint, err := url.Parse(raw)
	if err != nil || endpoint.Hostname() != "127.0.0.1" {
		panic("provider fixture needs the loopback server")
	}
	http.DefaultTransport = providerFixtureTransport{endpoint.Host, provider, http.DefaultTransport}
}
