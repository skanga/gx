package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gx/internal/gateway"
	"gx/internal/testutil"
)

func TestBuiltinTitleRequests(t *testing.T) {
	for _, protocol := range []string{"gateway", "codex", "grok"} {
		for _, change := range []string{"none", "rotate", "switch", "twice", "forbidden", "static"} {
			if protocol == "grok" && change == "static" {
				continue
			} // Grok always uses its saved subscription.
			t.Run(protocol+"/"+change, func(t *testing.T) {
				home := testutil.Workspace(t)
				t.Setenv("GX_HOME", home)
				t.Setenv("VERCEL_OIDC_TOKEN", "")
				t.Setenv("AI_GATEWAY_API_KEY", "")
				const origin = "http://127.0.0.1:4321"
				t.Setenv("GX_GATEWAY_BASE_URL", origin)
				t.Setenv("GX_TEST_OAUTH_ISSUER_URL", origin)
				c := Client{Model: "coding", Protocol: protocol, BaseURL: origin, issuer: origin, AuthPath: filepath.Join(home, "codex.json")}
				save := func(key, scope string) error {
					if protocol == "grok" {
						data, err := json.Marshal(object{"version": 1, "access_token": key, "refresh_token": "unused", "account_id": scope, "expires_at_ms": time.Now().Add(-time.Hour).UnixMilli()})
						if err != nil {
							return err
						}
						return gateway.WritePrivateFile(filepath.Join(home, "grok-auth.json"), data)
					}
					if protocol == "codex" {
						return c.save(credentials{AccessToken: key, RefreshToken: "unused", AccountID: scope, ExpiresAt: time.Now().Add(-time.Hour)})
					}
					b, err := json.Marshal(object{"login_id": strings.Repeat("a", 32), "issuer": origin, "client_id": "fixture", "access_token": key, "refresh_token": "unused", "team_id": scope, "expires_at": 1})
					if err != nil {
						return err
					}
					return gateway.WritePrivateFile(filepath.Join(home, gateway.LoginFile), b)
				}
				if change == "static" {
					if protocol == "gateway" {
						t.Setenv("AI_GATEWAY_API_KEY", "first")
					} else {
						c.APIKey = "first"
					}
				} else if err := save("first", "team_a"); err != nil {
					t.Fatal(err)
				}
				calls := 0
				c.HTTP = localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					calls++
					var body object
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
						t.Error(err)
					}
					if tools, _ := body["tools"].([]any); len(tools) != 0 {
						t.Error("unexpected tools")
					}
					if protocol == "gateway" {
						choice, _ := body["toolChoice"].(map[string]any)
						if choice["type"] != "none" || r.URL.Path != "/v4/ai/language-model" || r.Header.Get("ai-language-model-id") != "openai/gpt-5.6-luna" || body["maxOutputTokens"] != float64(128) {
							t.Error(r.URL.Path, body)
						}
					} else if protocol == "grok" {
						if r.URL.Path != "/v1/responses" || r.Header.Get("x-grok-user-id") != "team_a" || body["model"] != "grok-4.5" {
							t.Error("incorrect Grok title request")
						}
					} else if body["tool_choice"] != "none" || r.URL.Path != "/responses" || body["model"] != "gpt-5.6-luna" || body["max_output_tokens"] != nil {
						t.Error(r.URL.Path, body)
					}
					key := "first"
					if calls == 2 {
						key = "second"
					}
					if r.Header.Get("Authorization") != "Bearer "+key {
						t.Error("incorrect credential")
					}
					if calls == 1 || change == "twice" {
						scope := "team_a"
						if change == "switch" {
							scope = "team_b"
						}
						if change == "rotate" || change == "switch" || change == "twice" || change == "forbidden" {
							replacement := "second"
							if calls == 2 {
								replacement = "third"
							}
							if err := save(replacement, scope); err != nil {
								t.Error(err)
							}
						}
						status := 401
						if change == "forbidden" {
							status = 403
						}
						w.WriteHeader(status)
						return
					}
					if protocol == "gateway" {
						io.WriteString(w, events(`{"type":"text-delta","delta":"Title"}`, `{"type":"finish","finishReason":{"unified":"stop"}}`))
					} else {
						io.WriteString(w, events(`{"type":"response.output_text.delta","delta":"Title"}`, responseEnd))
					}
				}))
				if protocol == "grok" {
					pipe := c.HTTP.Transport
					c.HTTP.Transport = googleTransport(func(req *http.Request) (*http.Response, error) {
						req = req.Clone(req.Context())
						req.URL.Scheme = "http"
						return pipe.RoundTrip(req)
					})
				}
				title, err := c.GenerateTitle(context.Background(), c.TitleModel(), "first prompt")
				expected := 1
				if change == "rotate" || change == "twice" {
					expected = 2
				}
				if calls != expected || (err == nil) != (change == "rotate") || change == "rotate" && title != "Title" {
					t.Fatal(calls, title, err)
				}
			})
		}
	}
}

func TestTitleModelTracksGatewayPassCoverage(t *testing.T) {
	t.Setenv("GX_HOME", t.TempDir())
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	t.Setenv("AI_GATEWAY_API_KEY", "team-one")
	c := Client{Protocol: "gateway", Model: "coding"}
	c.capabilityCatalog.Store(&capabilityCatalog{connection: c.ConnectionID(), credential: c.catalogCredential(), models: map[string]Capabilities{"Coding": {TokenPass: true}, "ZAI/GLM-5.3-FLASH": {TokenPass: true}}})
	if got := c.TitleModel(); got != "zai/glm-5.3-flash" {
		t.Fatal(got)
	}
	c.Model = "other"
	if got := c.TitleModel(); got != "openai/gpt-5.6-luna" {
		t.Fatal(got)
	}
	c.Model = "coding"
	t.Setenv("AI_GATEWAY_API_KEY", "team-two")
	if got := c.TitleModel(); got != "openai/gpt-5.6-luna" {
		t.Fatal(got)
	}
}

func TestGatewayReviewModelSelection(t *testing.T) {
	t.Setenv("GX_HOME", t.TempDir())
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	const origin = "http://127.0.0.1:4321"
	t.Setenv("GX_GATEWAY_BASE_URL", origin)
	for _, tc := range []struct {
		name, override, want string
		pass                 bool
	}{
		{"default", "", "openai/gpt-5.6-luna", false},
		{"pass", "", tokenPassDefaultModel, true},
		{"override", "custom/reviewer", "custom/reviewer", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := Client{Protocol: "gateway", Model: "coding", BaseURL: origin}
			if tc.pass {
				c.capabilityCatalog.Store(&capabilityCatalog{connection: c.ConnectionID(), credential: c.catalogCredential(), models: map[string]Capabilities{
					"coding": {TokenPass: true}, tokenPassDefaultModel: {TokenPass: true},
				}})
			}
			c.HTTP = localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if got := r.Header.Get("ai-language-model-id"); got != tc.want {
					t.Errorf("requested reviewer %q, want %q", got, tc.want)
				}
				io.WriteString(w, events(`{"type":"text-delta","delta":"allow"}`, `{"type":"finish","finishReason":{"unified":"stop"}}`))
			}))
			msg, err := c.ReviewWithModel(context.Background(), nil, nil, tc.override)
			if err != nil || msg.Content != "allow" || c.Model != "coding" {
				t.Fatalf("review %q, primary model %q, error %v", msg.Content, c.Model, err)
			}
		})
	}
}
