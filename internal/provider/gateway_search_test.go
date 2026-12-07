package provider

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"gx/internal/model"
)

func TestGatewaySearchReplay(t *testing.T) {
	frames := []string{
		`{"type":"reasoning-start","id":"r"}`,
		`{"type":"reasoning-delta","id":"r","delta":"inspect"}`,
		`{"type":"reasoning-end","id":"r","providerMetadata":{"anthropic":{"signature":"signed"}}}`,
		`{"type":"text-delta","delta":"Before"}`,
		`{"type":"tool-call","toolName":"exa_search","toolCallId":"s","input":{"query":"terms"}}`,
		`{"type":"tool-result","toolCallId":"s","result":{"results":[]}}`,
		`{"type":"text-delta","delta":"After"}`,
		`{"type":"finish","finishReason":{"unified":"stop"}}`,
	}
	msg, err := readGatewaySearchReply(context.Background(), strings.NewReader("data: "+strings.Join(frames, "\n\ndata: ")+"\n\n"), nil, "m", "exa_search")
	if err != nil || msg.Gateway == nil || msg.Gateway.Continue || msg.Content != "BeforeAfter" {
		t.Fatal(msg, err)
	}
	saved, err := json.Marshal(msg)
	if err != nil {
		t.Fatal(err)
	}
	var restored model.Message
	if err = json.Unmarshal(saved, &restored); err != nil {
		t.Fatal(err)
	}
	prompt, err := json.Marshal(gatewayBody([]model.Message{restored}, nil)["prompt"])
	if err != nil {
		t.Fatal(err)
	}
	var rows []struct {
		Content []struct {
			Type, Text      string
			ProviderOptions struct{ Anthropic struct{ Signature string } }
			Output          struct{ Value struct{ Results []string } }
		}
	}
	if err = json.Unmarshal(prompt, &rows); err != nil || len(rows) != 1 || len(rows[0].Content) != 5 {
		t.Fatalf("invalid replay %s: %v", prompt, err)
	}
	p := rows[0].Content
	if p[0].ProviderOptions.Anthropic.Signature != "signed" || p[1].Text != "Before" || p[2].Type != "tool-call" || p[3].Output.Value.Results == nil || p[4].Text != "After" {
		t.Fatalf("unexpected replay %s", prompt)
	}
}
