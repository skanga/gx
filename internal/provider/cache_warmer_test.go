package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"gx/internal/gateway"
	"gx/internal/model"
	"gx/internal/promptcache"
	"gx/internal/testutil"
)

func TestWarmPingBody(t *testing.T) {
	for _, tc := range []struct{ body, want string }{
		{` { "prompt": {"maxOutputTokens":90}, "maxOutputTokens" : 72000 } `, ` { "prompt": {"maxOutputTokens":90}, "maxOutputTokens" : 1 } `},
		{`{"text":"maxOutputTokens"}`, `{"text":"maxOutputTokens","maxOutputTokens":1}`},
		{`{}`, `{"maxOutputTokens":1}`},
		{`{"maxOutputTokens":true}`, ""},
		{`{"maxOutputTokens":2,"maxOutputTokens":4}`, ""},
		{`[]`, ""},
	} {
		if got := string(warmPingBody([]byte(tc.body))); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.body, got, tc.want)
		}
	}
}

func TestGatewayWarmPingStopsOnMissAndRecordsUsage(t *testing.T) {
	t.Setenv("GX_HOME", t.TempDir())
	t.Setenv("GX_TEST_CACHE_WARMING_TTL_MS", "1000")
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8765")
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	var warmer promptcache.Warmer
	defer warmer.Close()
	var recorded []*model.Usage
	ctx := model.WithConversationID(context.Background(), "child_42")
	ctx = model.WithParentConversationID(ctx, "main_9")
	ctx = promptcache.WithSession(ctx, &warmer, func(u *model.Usage) error {
		recorded = append(recorded, u)
		return nil
	})
	type request struct {
		body    string
		headers http.Header
	}
	requests := make(chan request, 8)
	client := Client{Model: "anthropic/claude-sonnet-5.5", Protocol: "gateway"}
	client.capabilityCatalog.Store(&capabilityCatalog{connection: client.ConnectionID(), credential: client.catalogCredential(), models: map[string]Capabilities{client.Model: {ContextWindow: 128000, MaxOutputTokens: 64000}}})
	client.HTTP = &http.Client{Transport: compactionExchange(func(r *http.Request) (*http.Response, error) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		requests <- request{string(b), r.Header.Clone()}
		finish := `{"type":"finish","finishReason":{"unified":"stop"},"usage":{"inputTokens":{"total":100,"cacheRead":0,"cacheWrite":92},"outputTokens":{"total":1}}}`
		stream := events(`{"type":"text-delta","delta":"OK"}`, finish)
		if strings.Contains(string(b), `"maxOutputTokens":1`) {
			stream = events(strings.Replace(finish, `"stop"`, `"length"`, 1))
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(stream))}, nil
	})}
	turn := func() {
		t.Helper()
		_, err := client.turnRequest(ctx, []model.Message{{Role: "user", Content: "hello"}}, nil, nil, client.Model, "", false, false, nil, conversationRequest, false)
		if err != nil {
			t.Fatal(err)
		}
	}
	turn()
	real := <-requests
	if !strings.Contains(real.body, `"maxOutputTokens":64000`) {
		t.Fatal("missing catalog output limit")
	}
	if real.headers.Get("x-session-affinity") != "child_42" || real.headers.Get("x-session-id") != "child_42" || real.headers.Get("x-ai-trace-id") != "child_42" || real.headers.Get("x-ai-trace-kind") != "subagent" || real.headers.Get("x-ai-parent-trace-id") != "main_9" {
		t.Fatal(real.headers)
	}
	select {
	case ping := <-requests:
		if ping.body != string(warmPingBody([]byte(real.body))) || !reflect.DeepEqual(ping.headers, real.headers) {
			t.Fatal("ping changed the prompt or headers")
		}
	case <-time.After(3 * time.Second):
		t.Fatal("missing idle ping")
	}
	select {
	case <-requests:
		t.Fatal("missed cache entry was pinged again")
	case <-time.After(time.Second):
	}
	turn()
	if len(recorded) != 1 || recorded[0].CacheWrite == nil || *recorded[0].CacheWrite != 92 || recorded[0].Output == nil || *recorded[0].Output != 1 {
		t.Fatalf("recorded usage: %#v", recorded)
	}
}

func TestWarmPingResendsOnlyWithStoredReplacement(t *testing.T) {
	for _, tc := range []struct {
		name, token, team, id string
		cancel                bool
		sends                 int
	}{
		{"rotated", "new-token", "team_a", "a", false, 2},
		{"unchanged", "old-token", "team_a", "a", false, 1},
		{"changed team", "new-token", "team_b", "a", false, 1},
		{"changed login", "new-token", "team_a", "b", false, 1},
		{"cancelled", "new-token", "team_a", "a", true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := testutil.Workspace(t)
			const issuer = "http://127.0.0.1:8765"
			t.Setenv("GX_HOME", home)
			t.Setenv("GX_TEST_OAUTH_ISSUER_URL", issuer)
			t.Setenv("VERCEL_OIDC_TOKEN", "")
			t.Setenv("AI_GATEWAY_API_KEY", "")
			save := func(token, team, id string) {
				t.Helper()
				b, err := json.Marshal(map[string]any{"issuer": issuer, "login_id": strings.Repeat(id, 32), "client_id": "fixture", "team_id": team, "access_token": token, "expires_at": time.Now().Add(time.Hour).Unix()})
				if err != nil {
					t.Fatal(err)
				}
				if err = gateway.WritePrivateFile(filepath.Join(home, gateway.LoginFile), b); err != nil {
					t.Fatal(err)
				}
			}
			save("old-token", "team_a", "a")
			auth := gateway.LocalRequestAuth()
			if auth.Source != "Vercel login" {
				t.Fatal("fixture login unavailable")
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			req, err := http.NewRequestWithContext(context.WithValue(ctx, gatewayPingAuthKey{}, gatewayPingSnapshot{auth: auth, started: time.Now()}), http.MethodPost, issuer, nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer "+auth.Key)
			req.Header.Set("x-vercel-ai-gateway-team", auth.Team)
			calls := 0
			client := Client{HTTP: &http.Client{Transport: compactionExchange(func(r *http.Request) (*http.Response, error) {
				calls++
				if calls == 1 {
					save(tc.token, tc.team, tc.id)
					if tc.cancel {
						cancel()
					}
					return &http.Response{StatusCode: 401, Body: http.NoBody}, nil
				}
				if calls > 2 || r.Header.Get("Authorization") != "Bearer new-token" || r.Header.Get("x-vercel-ai-gateway-team") != "team_a" {
					t.Fatal("resend used incorrect credentials")
				}
				result := events(`{"type":"finish","finishReason":{"unified":"length"},"usage":{"inputTokens":{"total":8,"cacheRead":8},"outputTokens":{"total":1}}}`)
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(result))}, nil
			})}}
			ping := client.gatewayCachePing(req, []byte(`{"prompt":[]}`), "anthropic/claude")
			_, _, err = ping(ctx, time.Now().Add(time.Minute))
			if (err == nil) != (tc.sends == 2) || calls != tc.sends {
				t.Fatalf("sent %d requests, error %v", calls, err)
			}
		})
	}
}
