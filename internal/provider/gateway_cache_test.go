package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"gx/internal/model"
)

// These model families and marker shapes mirror the fx Gateway builder tests.
func TestGatewayPromptCaching(t *testing.T) {
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8765")
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	history := []model.Message{
		{Role: "system", Content: "baseprojectturn", CacheBreaks: [2]int{4, 11}},
		{Role: "user", Content: "question"},
	}
	for _, tc := range []struct{ name, marker string }{
		{"anthropic/claude-sonnet-5.5", `{"anthropic":{"cacheControl":{"type":"ephemeral"}}}`},
		{"openai/gpt-6.1-sol", `{"openai":{"promptCacheBreakpoint":{"mode":"explicit"}}}`},
		{"openai/gpt-5.6-luna", `{"openai":{"promptCacheBreakpoint":{"mode":"explicit"}}}`},
		{"amazon/nova-pro", `{"bedrock":{"cachePoint":{"type":"default"}}}`},
		{"amazon/nova-2-lite", `{"bedrock":{"cachePoint":{"type":"default"}}}`},
		{"openai/gpt-5", ""}, {"google/gemini-3-flash", ""},
	} {
		for _, purpose := range []requestPurpose{conversationRequest, reviewRequest} {
			client := Client{Model: tc.name, Protocol: "gateway"}
			client.HTTP = &http.Client{Transport: compactionExchange(func(req *http.Request) (*http.Response, error) {
				var body struct {
					Prompt []struct {
						Content         json.RawMessage
						ProviderOptions json.RawMessage
					}
					ProviderOptions map[string]map[string]any
				}
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				expected := len(history)
				if purpose == conversationRequest && tc.marker != "" {
					expected += 2
				}
				if len(body.Prompt) != expected {
					t.Fatalf("%s: %#v", tc.name, body.Prompt)
				}
				for i, p := range body.Prompt {
					want := ""
					if purpose == conversationRequest && tc.marker != "" && i < 2 {
						want = tc.marker
					}
					if string(p.ProviderOptions) != want {
						t.Fatalf("%s part %d: %s", tc.name, i, p.ProviderOptions)
					}
				}
				if purpose == conversationRequest && body.ProviderOptions["gateway"]["caching"] != "auto" {
					t.Fatal(body.ProviderOptions)
				}
				if purpose == reviewRequest {
					if body.ProviderOptions["gateway"] != nil {
						t.Fatal(body.ProviderOptions)
					}
					if strings.HasPrefix(tc.marker, `{"openai"`) && !reflect.DeepEqual(body.ProviderOptions["openai"]["promptCacheOptions"], map[string]any{"mode": "explicit"}) {
						t.Fatal(body.ProviderOptions)
					}
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(events(`{"type":"text-delta","delta":"OK"}`, `{"type":"finish","finishReason":{"unified":"stop"}}`)))}, nil
			})}
			if _, err := client.turnRequest(context.Background(), history, nil, nil, tc.name, "", false, false, nil, purpose, false); err != nil {
				t.Fatal(tc.name, err)
			}
		}
	}
}
