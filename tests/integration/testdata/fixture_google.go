// Route the compiled terminal's Gemini requests to the local HTTP fixture.
package main

import (
	"fmt"
	"net/http"
	"net/url"
	"os"
)

type googleFixtureTransport struct {
	host string
	base http.RoundTripper
}

func (t googleFixtureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Host != "generativelanguage.googleapis.com" {
		return nil, fmt.Errorf("unexpected host in Google fixture: %s", req.URL.Host)
	}
	req = req.Clone(req.Context())
	req.URL.Scheme, req.URL.Host, req.Host = "http", t.host, t.host
	return t.base.RoundTrip(req)
}

func init() {
	if os.Getenv("GX_FIXTURE_GOOGLE") != "1" {
		return
	}
	endpoint, err := url.Parse(os.Getenv("GX_BASE_URL"))
	if err != nil || endpoint.Hostname() != "127.0.0.1" {
		panic("Google fixture needs the loopback server")
	}
	http.DefaultTransport = googleFixtureTransport{endpoint.Host, http.DefaultTransport}
}
