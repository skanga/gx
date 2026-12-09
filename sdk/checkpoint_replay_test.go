package sdk_test

import (
	"bytes"
	"context"
	"io"
	"net/http"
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
