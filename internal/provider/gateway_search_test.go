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

func TestGatewayToolAdmission(t *testing.T) {
	const search = `{"type":"tool-call","toolName":"exa_search","toolCallId":"s","input":{"query":"tea"}}`
	const local = `{"type":"tool-call","toolName":"read_file","toolCallId":"r","input":{"path":"x"}}`
	const partial = `{"type":"tool-result","toolCallId":"s","preliminary":true,"result":{"partial":true}}`
	const final = `{"type":"tool-result","toolCallId":"s","result":{"results":[]}}`
	const finish = `{"type":"finish","finishReason":{"unified":"tool-calls"}}`
	const invalidResult = "MalformedProviderResultIdentity"
	const invalidID = "MalformedAuthoritativeToolIdentity"
	for _, tc := range []struct {
		name   string
		frames []string
		want   string
	}{
		{"preliminary then final", []string{search, partial, final}, ""},
		{"preliminary only", []string{search, partial}, invalidResult},
		{"preliminary after final", []string{search, final, partial}, invalidResult},
		{"unsolicited result", []string{final}, invalidResult},
		{"result before call", []string{final, search}, invalidResult},
		{"null result", []string{search, `{"type":"tool-result","toolCallId":"s","result":null}`}, invalidResult},
		{"invalid preliminary", []string{search, `{"type":"tool-result","toolCallId":"s","preliminary":null,"result":{}}`}, invalidResult},
		{"duplicate local IDs", []string{local, local}, invalidID},
		{"ambiguous result", []string{search, search, final}, invalidResult},
		{"null execution flag", []string{strings.Replace(search, `"input"`, `"providerExecuted":null,"input"`, 1)}, invalidResult},
		{"local result", []string{local, `{"type":"tool-result","toolCallId":"r","result":{}}`}, invalidResult},
		{"explicitly local", []string{strings.Replace(search, `"input"`, `"providerExecuted":false,"input"`, 1), final}, invalidResult},
		{"unknown local ID", []string{strings.Replace(local, `"r"`, "null", 1)}, invalidID},
		{"non-string result ID", []string{search, strings.Replace(final, `"s"`, "7", 1)}, invalidResult},
	} {
		t.Run(tc.name, func(t *testing.T) {
			msg, err := readGatewaySearchReply(context.Background(), strings.NewReader(events(append(tc.frames, finish)...)), nil, "m", "exa_search")
			if tc.want != "" {
				if err == nil || err.Error() != tc.want || len(msg.Calls) > 0 || msg.Gateway != nil {
					t.Fatalf("reply %+v, error %v", msg, err)
				}
				return
			}
			raw, _ := json.Marshal(msg.Gateway)
			if err != nil || msg.Gateway == nil || !strings.Contains(string(raw), "results") || strings.Contains(string(raw), "partial") {
				t.Fatalf("replayed %s, error %v", raw, err)
			}
		})
	}
}
