package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
)

func TestRefusedLoginWords(t *testing.T) {
	for _, tc := range []struct{ header, suffix string }{
		{"", ""},
		{`Basic realm="Bearer error=ignored"`, ""},
		{`Basic realm="a, b", Bearer error=invalid_token, error_description="No authorization provided"`, ` (invalid_token: "No authorization provided")`},
		{`Basic abc=, Bearer error="invalid_token", Basic realm="other", error_description="ignore"`, " (invalid_token)"},
		{`Bearer error="bad code", error_description="x). Signed in to docs"`, ` ("x). Signed in to docs")`},
		{`Bearer error_description="say \"hi\"\\"`, ` ("say \"hi\"\\")`},
		{`Bearer error=private-fixture, error_description="token private-fixture refused"`, ` ("token [redacted] refused")`},
	} {
		h := make(http.Header)
		h.Add("WWW-Authenticate", tc.header)
		err := refusedLogin("docs", "saved", "private-fixture", h)
		if got := err.Error(); got != "docs refused the saved login"+tc.suffix {
			t.Errorf("%q got %q", tc.header, got)
		}
	}
	h := make(http.Header)
	h.Add("WWW-Authenticate", "Bearer error_description=\"bad\x7f\u009b"+strings.Repeat("x", 1000)+"\"")
	words := refusedLogin("docs", "new", "", h).Error()
	if strings.ContainsAny(words, "\x7f\u009b") || len(words) > 280 || !strings.Contains(words, strings.Repeat("x", 50)) {
		t.Fatalf("unbounded or unsafe challenge: %q", words)
	}
}

func TestRefusedSavedLoginOnCommandAndSearch(t *testing.T) {
	ctx := context.Background()
	storage, cwd := t.TempDir(), t.TempDir()
	const url = "https://fixture.example/mcp"
	if err := Command(ctx, storage, cwd, []string{"add", "--no-login", "docs", url}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	var r Runtime
	defer r.Close()
	if _, err := r.Refresh(ctx, storage, cwd); err != nil {
		t.Fatal(err)
	}
	grant := `{"access":"private-fixture","method":"none","client_id":"test","resource":"https://fixture.example/mcp","token_endpoint":"https://issuer.example/token"}`
	if _, _, err := storedCredential(ctx, storage, cwd, *r.server("docs"), &credentialEdit{replacement: &grant}); err != nil {
		t.Fatal(err)
	}
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	var attempts, refreshes atomic.Int32
	http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if req.URL.Host == "issuer.example" {
			refreshes.Add(1)
			return &http.Response{StatusCode: 400, Body: io.NopCloser(strings.NewReader(`{"error":"invalid_grant"}`))}, nil
		}
		attempts.Add(1)
		if req.Header.Get("Authorization") != "Bearer private-fixture" {
			t.Fatal("missing fixture login")
		}
		h := make(http.Header)
		h.Add("WWW-Authenticate", `Basic realm="docs", Bearer error=invalid_token, error_description="No authorization provided"`)
		return &http.Response{StatusCode: 401, Header: h, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	const why = `docs refused the saved login (invalid_token: "No authorization provided").`
	for _, asJSON := range []bool{false, true} {
		args := []string{"show", "docs"}
		if asJSON {
			args = append(args, "--json")
		}
		var out bytes.Buffer
		err := r.Command(ctx, storage, cwd, args, &out, io.Discard)
		if !errors.Is(err, ErrReported) {
			t.Fatal(err)
		}
		if asJSON {
			var d ServerDetails
			if json.Unmarshal(out.Bytes(), &d) != nil || d.Status != "needs_login" || d.Error == nil || *d.Error != why {
				t.Fatal(out.String())
			}
		} else if !strings.Contains(out.String(), why) || !strings.Contains(out.String(), "gx mcp login docs") {
			t.Fatal(out.String())
		}
	}
	result, err := r.Search("", "docs")
	if err != nil || result.Authentication == nil || !result.Authentication.Interactive || !strings.Contains(result.Authentication.Message, strings.ReplaceAll(why, "\"", "&quot;")) {
		t.Fatal(result, err)
	}
	for _, lookup := range []func() (string, error){func() (string, error) { return r.Lookup("list", "docs") }, func() (string, error) { return r.Open("docs") }} {
		_, err := lookup()
		if err == nil || !strings.Contains(err.Error(), why) || !strings.Contains(err.Error(), "gx mcp login docs") {
			t.Fatal(err)
		}
	}
	if got := attempts.Load(); got != 1 {
		t.Fatalf("sent %d requests with the refused token, want one", got)
	}
	// An issuer can supply the same access token with a new refresh token.
	// The changed grant gets one attempt, even within the current tool turn.
	updated := strings.Replace(grant, `"method":`, `"refresh":"replacement","method":`, 1)
	if _, _, err := storedCredential(ctx, storage, cwd, *r.server("docs"), &credentialEdit{replacement: &updated}); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		result, err := r.Search("", "docs")
		if err != nil || result.Authentication == nil {
			t.Fatalf("expected refresh refusal, got %+v, %v", result, err)
		}
	}
	if attempts.Load() != 2 || refreshes.Load() != 1 {
		t.Fatalf("after grant change got %d resource requests and %d refreshes", attempts.Load(), refreshes.Load())
	}
}
