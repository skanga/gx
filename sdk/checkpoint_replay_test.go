package sdk_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/provider"
	"gx/internal/session"
)

func TestCodexCheckpointReplayAuthority(t *testing.T) {
	var body []byte
	client := provider.Client{Protocol: "codex", Model: "fixture", APIKey: "fixture", HTTP: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		var err error
		body, err = io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		return response(r, `{"type":"response.completed","response":{"status":"completed","output":[{"type":"reasoning","id":"r1","encrypted_content":"opaque-test-value","summary":[]},{"type":"message","role":"assistant","content":[{"type":"output_text","text":"Done."}]}]}}`), nil
	})}}
	ctx := context.Background()
	first, err := client.Turn(ctx, nil, nil, nil)
	if err != nil || first.Codex == nil {
		t.Fatalf("missing Codex response: %v", err)
	}
	source := session.NewEphemeral(t.TempDir())
	if err := source.Append(model.Message{Role: "user", Content: "remember"}); err != nil {
		t.Fatal(err)
	}
	if err := source.Append(first); err != nil {
		t.Fatal(err)
	}
	b, err := source.EngineCheckpoint()
	if err != nil {
		t.Fatal(err)
	}
	target := session.NewEphemeral(t.TempDir())
	if err := target.RestoreEngineCheckpoint(b); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		model, endpoint string
		want            bool
	}{{"fixture", "", true}, {"other", "", false}, {"fixture", "https://different.invalid", false}} {
		client.Model, client.BaseURL = tc.model, tc.endpoint
		if _, err := client.Turn(ctx, target.Messages(), nil, nil); err != nil {
			t.Fatal(err)
		}
		if bytes.Contains(body, []byte("opaque-test-value")) != tc.want {
			t.Errorf("wrong replay for model %q endpoint %q", tc.model, tc.endpoint)
		}
	}
}

func TestGatewayHostedCheckpointResume(t *testing.T) {
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	var requests int
	frames := []string{
		`{"type":"reasoning-start","id":"r"}`,
		`{"type":"reasoning-delta","id":"r","delta":"retained"}`,
		`{"type":"reasoning-end","id":"r","providerMetadata":{"vertex":{"thoughtSignature":"reasoning-sig"}}}`,
		`{"type":"tool-call","toolCallId":"lookup","toolName":"exa_search","input":{"query":"fixture"},"providerExecuted":true,"providerMetadata":{"vertex":{"thoughtSignature":"call-sig"}}}`,
		`{"type":"tool-result","toolCallId":"lookup","result":{"content":"stored-provider-evidence"}}`,
		`{"type":"text-delta","id":"answer","delta":"remembered"}`,
		`{"type":"finish","finishReason":{"unified":"stop","raw":"stop"},"usage":{"inputTokens":{"total":2},"outputTokens":{"total":2}}}`,
	}
	client := provider.Client{Protocol: "gateway", Model: "fixture", APIKey: "fixture", HTTP: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		requests++
		if requests == 2 {
			body, err := io.ReadAll(r.Body)
			if err != nil {
				return nil, err
			}
			for _, s := range []string{`"type":"tool-call"`, `"type":"tool-result"`, "reasoning-sig", "call-sig", "stored-provider-evidence", "remembered"} {
				if bytes.Count(body, []byte(s)) != 1 {
					t.Errorf("expected one %s in %s", s, body)
				}
			}
			if bytes.Count(body, []byte(`"toolCallId":"lookup"`)) != 2 {
				t.Error("lost provider call/result identity")
			}
		}
		return response(r, strings.Join(frames, "\n\ndata: ")), nil
	})}}
	ctx := context.Background()
	user := model.Message{Role: "user", Content: "remember this"}
	first, err := client.Turn(ctx, []model.Message{user}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	source := session.NewEphemeral(t.TempDir())
	for _, m := range []model.Message{user, first} {
		if err := source.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		b, err := source.EngineCheckpoint()
		if err != nil {
			t.Fatal(err)
		}
		source = session.NewEphemeral(t.TempDir())
		if err := source.RestoreEngineCheckpoint(b); err != nil {
			t.Fatal(err)
		}
	}
	for _, m := range source.Messages() {
		if len(m.Calls) > 0 {
			t.Fatal("restored provider call as a local tool")
		}
	}
	if _, err := client.Turn(ctx, append(source.Messages(), model.Message{Role: "user", Content: "continue"}), nil, nil); err != nil {
		t.Fatal(err)
	}
	if requests != 2 {
		t.Fatalf("got %d provider requests", requests)
	}
}
