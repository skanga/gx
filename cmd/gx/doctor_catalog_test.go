package main

import (
	"context"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gx/internal/gateway"
	"gx/internal/provider"
)

func TestDoctorGatewayCatalog(t *testing.T) {
	const origin = "http://127.0.0.1:8765"
	const models = `{"data":[{"id":"fixture"}]}`
	t.Setenv("GX_GATEWAY_BASE_URL", origin)
	t.Setenv("GX_TEST_OAUTH_ISSUER_URL", origin)
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	t.Setenv("AI_GATEWAY_API_KEY", "private-key")
	orig := http.DefaultTransport
	defer func() { http.DefaultTransport = orig }()
	for _, tc := range []struct {
		name                      string
		status                    int
		body, auth, other, detail string
	}{
		{"accepted", 200, models, "ok", "model:ok", "fixture is available"},
		{"missing", 200, `{"data":[{"id":"other"}]}`, "ok", "model:fail", "not an available model"},
		{"public after refusal", 401, "", "fail", "model:ok", "fixture is available"},
		{"teamless", 200, models, "warn", "model:ok", "fixture is available"},
		{"busy", 429, "", "warn", "provider:warn", "rate-limited"},
		{"server", 500, "", "warn", "provider:fail", "answered the check with an error"},
		{"invalid", 200, "not json", "warn", "provider:fail", "cannot read"},
		{"deadline", 0, "", "warn", "provider:fail", "could not reach"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("GX_HOME", home)
			if tc.name == "teamless" {
				t.Setenv("AI_GATEWAY_API_KEY", "")
				if err := gateway.WritePrivateFile(filepath.Join(home, "vercel-auth.json"), []byte(`{"login_id":"aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa","client_id":"fixture","issuer":"http://127.0.0.1:8765","expires_at":4102444800,"access_token":"private-token"}`)); err != nil {
					t.Fatal(err)
				}
			}
			seen := make(chan string, 4)
			http.DefaultTransport = editorTransport(func(r *http.Request) (*http.Response, error) {
				if r.URL.String() != origin+"/coding-agent/v1/models" || r.Method != "GET" {
					t.Error("unexpected request")
				}
				auth := r.Header.Get("Authorization")
				seen <- auth
				if tc.name == "deadline" {
					<-r.Context().Done()
					return nil, r.Context().Err()
				}
				status, body := tc.status, tc.body
				if auth == "" && tc.status == 401 {
					status, body = 200, models
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			d := diagnosis{Model: "fixture"}
			c := &provider.Client{Protocol: "gateway", Model: "fixture"}
			d.checkProvider(home, c)
			ctx, cancel := context.WithTimeout(context.Background(), time.Second)
			defer cancel()
			if tc.name == "deadline" {
				ctx, cancel = context.WithTimeout(ctx, 100*time.Millisecond)
				defer cancel()
			}
			d.startCatalog(ctx, c)()
			if len(d.Checks) != 3 || d.OK+d.Warnings+d.Failures != 3 {
				t.Fatal(d.Checks)
			}
			a, b := d.Checks[1], d.Checks[2]
			if a.Name != "auth" || a.Status != tc.auth || b.Name+":"+b.Status != tc.other || !strings.Contains(b.Detail, tc.detail) {
				t.Fatal(d.Checks)
			}
			if tc.name == "teamless" {
				if a.Fix != "gx teams" || len(seen) != 1 || <-seen != "" {
					t.Fatal(a)
				}
			} else if len(seen) == 0 || <-seen != "Bearer private-key" {
				t.Fatal("missing authenticated check")
			}
			if tc.status == 401 && (len(seen) != 1 || <-seen != "") {
				t.Fatal("missing anonymous fallback")
			}
		})
	}
}

func TestDoctorSubscriptionCatalog(t *testing.T) {
	for _, status := range []int{200, 401} {
		requests := 0
		c := &provider.Client{Protocol: "codex", Model: "fixture", APIKey: "test-token", HTTP: &http.Client{Transport: editorTransport(func(r *http.Request) (*http.Response, error) {
			requests++
			if r.Method != "GET" || !strings.HasSuffix(r.URL.Path, "/models") {
				t.Error("unexpected subscription request")
			}
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(`{"models":[{"slug":"fixture","visibility":"list","supported_in_api":true},{"slug":"gpt-5.6-luna","visibility":"list","supported_in_api":true}]}`))}, nil
		})}}
		d := diagnosis{Model: "fixture"}
		d.checkProvider(t.TempDir(), c)
		d.startCatalog(context.Background(), c)()
		if requests != 1 || status == 200 && (d.Failures != 0 || d.OK != 3) || status == 401 && (d.Failures != 1 || d.Checks[1].Detail != "ChatGPT refused the credential") {
			t.Fatal(requests, d.Checks)
		}
	}
}
