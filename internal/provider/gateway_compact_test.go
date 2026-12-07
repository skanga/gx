package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"

	"gx/internal/model"
)

type compactionExchange func(*http.Request) (*http.Response, error)

func (f compactionExchange) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestGatewayCompactPrefix(t *testing.T) {
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8765")
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	for _, tc := range []struct{ name, frames, field, opaque string }{
		{"openai/gpt-6.1-sol", events(
			`{"type":"custom","kind":"openai.compaction","providerMetadata":{"openai":{"itemId":"cmp_1","encryptedContent":"sealed"}}}`,
			`{"type":"finish","finishReason":{"unified":"stop"}}`), "compactionTrigger", "sealed"},
		{"anthropic/claude-fable-5.2", events(
			`{"type":"text-start","id":"0","providerMetadata":{"anthropic":{"type":"compaction","signature":"signed"}}}`,
			`{"type":"text-delta","id":"0","delta":"Remember PLUM."}`, `{"type":"text-end","id":"0"}`,
			`{"type":"finish","finishReason":{"unified":"other","raw":"compaction"}}`), "compaction", "signed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := Client{Protocol: "gateway", Model: tc.name}
			client.HTTP = &http.Client{Transport: compactionExchange(func(req *http.Request) (*http.Response, error) {
				var body gatewayObject
				if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
					t.Fatal(err)
				}
				vendor, _, _ := strings.Cut(tc.name, "/")
				opt := body.object("providerOptions").object(vendor)
				if string(opt["compactionTrigger"]) != "true" && opt.object("compaction").str("type") != "summarize" || opt[tc.field] == nil || !strings.Contains(string(body["prompt"]), "original") {
					t.Fatal(body)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(tc.frames))}, nil
			})}
			reply, err := client.CompactPrefix(context.Background(), []model.Message{{Role: "user", Content: "original"}}, nil)
			if err != nil {
				t.Fatal(err)
			}
			raw, _ := json.Marshal(gatewayMessageParts(tc.name, reply))
			if !strings.Contains(string(raw), tc.opaque) {
				t.Fatal(string(raw))
			}
			raw, _ = json.Marshal(gatewayMessageParts("other", reply))
			if strings.Contains(string(raw), tc.opaque) {
				t.Fatal(string(raw))
			}
		})
	}
}

func TestGatewayCompactionRejectsOrdinaryAndMixedReplies(t *testing.T) {
	ctx := context.WithValue(context.Background(), gatewayCompactionKey{}, "anthropic")
	for _, frames := range [][]string{
		{`{"type":"text-delta","id":"0","delta":"ordinary summary"}`},
		{`{"type":"text-start","id":"0","providerMetadata":{"anthropic":{"type":"compaction","signature":""}}}`},
		{`{"type":"text-start","id":"0","providerMetadata":{"anthropic":{"type":"compaction","signature":"s"}}}`, `{"type":"text-start","id":"1"}`},
	} {
		frames = append(frames, `{"type":"finish","finishReason":{"unified":"other","raw":"compaction"}}`)
		if _, err := readGatewaySearchReply(ctx, strings.NewReader(events(frames...)), nil, "m", ""); err == nil {
			t.Fatal(frames)
		}
	}
}
