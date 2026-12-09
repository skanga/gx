package sdk_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"os"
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

func TestGatewayMixedCheckpointResume(t *testing.T) {
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	frames := []string{
		`{"type":"tool-call","toolCallId":"lookup","toolName":"exa_search","input":{"query":"fixture"},"providerExecuted":true,"providerMetadata":{"vertex":{"thoughtSignature":"search-sig"}}}`,
		`{"type":"tool-call","toolCallId":"read","toolName":"read_file","input":{"path":"go.mod"},"providerMetadata":{"vertex":{"thoughtSignature":"read-sig"}}}`,
		`{"type":"tool-result","toolCallId":"lookup","result":{"content":"search-evidence"}}`,
		`{"type":"finish","finishReason":{"unified":"tool-calls","raw":"tool-calls"},"usage":{"inputTokens":{"total":2},"outputTokens":{"total":2}}}`,
	}
	var requests int
	client := provider.Client{Protocol: "gateway", Model: "fixture", HTTP: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		requests++
		if requests == 1 {
			return response(r, strings.Join(frames, "\n\ndata: ")), nil
		}
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		for _, id := range []string{"lookup", "read"} {
			if bytes.Count(body, []byte(`"toolCallId":"`+id+`"`)) != 2 {
				t.Fatalf("missing call or result for %s: %s", id, body)
			}
		}
		for _, value := range []string{"search-sig", "read-sig", "search-evidence", "module fixture"} {
			if bytes.Count(body, []byte(value)) != 1 {
				t.Fatalf("wrong occurrence count for %s: %s", value, body)
			}
		}
		return response(r, strings.Join([]string{`{"type":"text-delta","delta":"done"}`, `{"type":"finish","finishReason":{"unified":"stop","raw":"stop"}}`}, "\n\ndata: ")), nil
	})}}
	ctx := context.Background()
	user := model.Message{Role: "user", Content: "search and read"}
	m, err := client.Turn(ctx, []model.Message{user}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(m.Calls) != 1 || m.Calls[0].ID != "read" {
		t.Fatalf("unexpected calls: %+v", m.Calls)
	}
	s := session.NewEphemeral(t.TempDir())
	for _, msg := range []model.Message{user, m, {Role: "tool", ToolCallID: "read", Content: "module fixture"}, {Role: "assistant", Content: "finished"}} {
		if err := s.Append(msg); err != nil {
			t.Fatal(err)
		}
	}
	for range 2 {
		b, err := s.EngineCheckpoint()
		if err != nil {
			t.Fatal(err)
		}
		s = session.NewEphemeral(t.TempDir())
		if err := s.RestoreEngineCheckpoint(b); err != nil {
			t.Fatal(err)
		}
	}
	ops := s.Operations()
	if len(ops) != 1 || ops[0].Call.ID != "read" || ops[0].Status != "completed" {
		t.Fatalf("unexpected operations: %+v", ops)
	}
	if _, err := client.Turn(ctx, append(s.Messages(), model.Message{Role: "user", Content: "continue"}), nil, nil); err != nil {
		t.Fatal(err)
	}
	if requests != 2 {
		t.Fatalf("unexpected number of requests: %d", requests)
	}
}

// The local fx Zig encoder produced the fixture from a screenshot tool result.
func TestFXCheckpointResumesWithScreenshot(t *testing.T) {
	b, err := os.ReadFile("../internal/session/testdata/engine-v2-tool-image.fxcp")
	if err != nil {
		t.Fatal(err)
	}
	s := session.NewEphemeral(t.TempDir())
	if err := s.RestoreEngineCheckpoint(b); err != nil {
		t.Fatal(err)
	}
	b, err = s.EngineCheckpoint()
	if err != nil {
		t.Fatal(err)
	}
	s = session.NewEphemeral(t.TempDir())
	if err := s.RestoreEngineCheckpoint(b); err != nil {
		t.Fatal(err)
	}
	msgs := s.Messages()
	if len(msgs) != 4 || msgs[2].ToolCallID != "shot" || len(msgs[2].Images) != 1 {
		t.Fatalf("missing screenshot: %+v", msgs)
	}
	img := msgs[2].Images[0]
	if img.SourceRef != "screen:1" || img.Width != 1 || img.Height != 1 {
		t.Fatalf("lost screenshot metadata: %+v", img)
	}
	t.Setenv("AI_GATEWAY_API_KEY", "fixture")
	requests := 0
	client := provider.Client{Protocol: "gateway", Model: "fixture", HTTP: &http.Client{Transport: transport(func(r *http.Request) (*http.Response, error) {
		requests++
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		for _, part := range []string{img.Base64, `"mediaType":"image/png"`, `"type":"tool-result"`} {
			if bytes.Count(body, []byte(part)) != 1 {
				t.Fatal("resumed request lost or duplicated screenshot evidence")
			}
		}
		return response(r, `{"type":"text-delta","delta":"seen"}`+"\n\ndata: "+`{"type":"finish","finishReason":{"unified":"stop","raw":"stop"}}`), nil
	})}}
	_, err = client.Turn(context.Background(), append(msgs, model.Message{Role: "user", Content: "describe the screenshot"}), nil, nil)
	if err != nil || requests != 1 {
		t.Fatalf("resume requests %d, error %v", requests, err)
	}
}
