package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"testing/iotest"

	"gx/internal/model"
	"gx/internal/profile"
)

func anthropicFixture(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile("testdata/anthropic_" + name + ".sse")
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestAnthropicRecordedExchange(t *testing.T) {
	callWire := anthropicFixture(t, "tool_call")
	textWire := anthropicFixture(t, "text")
	for _, wire := range []string{callWire, textWire} {
		if _, err := readAnthropic(iotest.OneByteReader(strings.NewReader(wire)), nil, true); err != nil {
			t.Fatal(err)
		}
	}
	requests := 0
	c := Client{Protocol: "custom", Model: "example", Connection: &profile.ModProvider{Name: "custom", Protocol: "anthropic-messages", BaseURL: "http://localhost/v1", ToolChoice: "send"}}
	c.HTTP = localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests++
		if r.URL.Path != "/v1/messages" || r.Header.Get("anthropic-version") != "2023-06-01" {
			t.Error("wrong Anthropic route or version")
		}
		var body struct {
			System   string
			Max      int `json:"max_tokens"`
			Messages []anthropicTurn
			Tools    []map[string]any
			Choice   map[string]string `json:"tool_choice"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Error(err)
			return
		}
		if body.System != "first\n\nsecond" || body.Max != 4096 || body.Choice["type"] != "auto" || len(body.Tools) != 1 || body.Tools[0]["input_schema"] == nil {
			t.Error(body)
		}
		if requests == 1 {
			io.WriteString(w, callWire)
			return
		}
		if len(body.Messages) != 3 || body.Messages[1].Content[0]["type"] != "tool_use" || body.Messages[2].Content[0]["tool_use_id"] != "call_xtq9b61r" || body.Messages[2].Content[0]["content"] != "file contents" {
			t.Error(body.Messages)
		}
		io.WriteString(w, textWire)
	}))
	h := []model.Message{{Role: "system", Content: "first"}, {Role: "developer", Content: "second"}, {Role: "user", Content: "read it"}}
	tools := []model.Tool{{Name: "read_file", Parameters: map[string]any{"type": "object"}}}
	call, err := c.Turn(context.Background(), h, tools, nil)
	if err != nil || len(call.Calls) != 1 || call.Calls[0].Arguments != `{"path":"/home/user/note.txt"}` || *call.Usage.Input != 152 || *call.Usage.Output != 24 {
		t.Fatal(call, err)
	}
	h = append(h, call, model.Message{Role: "tool", ToolCallID: call.Calls[0].ID, Content: "file contents"})
	var printed strings.Builder
	reply, err := c.Turn(context.Background(), h, tools, func(s string) { printed.WriteString(s) })
	if err != nil || printed.String() != "Ok." || reply.Content != "Ok." || *reply.Usage.Input != 36 || *reply.Usage.CacheRead != 35 || *reply.Usage.Output != 3 {
		t.Fatal(reply, err)
	}
}

func TestAnthropicThinkingReplay(t *testing.T) {
	wire := events(`{"type":"message_start","message":{}}`, `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"a"}}`,
		`{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"signed"}}`, `{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"redacted_thinking","data":"opaque"}}`, `{"type":"content_block_stop","index":1}`,
		`{"type":"message_delta","delta":{"stop_reason":"end_turn"}}`, `{"type":"message_stop"}`)
	c := Client{Protocol: "custom", Model: "model", Connection: &profile.ModProvider{Name: "custom", Protocol: "anthropic-messages", BaseURL: "http://localhost/v1"}}
	c.HTTP = localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, wire) }))
	h := []model.Message{{Role: "user", Content: "hi"}}
	m, err := c.Turn(context.Background(), h, nil, nil)
	if err != nil || m.Anthropic == nil || len(m.Anthropic.Blocks) != 2 || m.Content != "" {
		t.Fatal(m, err)
	}
	h = append(h, m, model.Message{Role: "user", Content: "continue"})
	for _, name := range []string{"model", "other"} {
		body, err := c.anthropicBody(name, h, nil)
		if err != nil {
			t.Fatal(err)
		}
		bytes, _ := json.Marshal(body)
		if strings.Contains(string(bytes), `"signature":"signed"`) != (name == "model") || strings.Contains(string(bytes), `"data":"opaque"`) != (name == "model") {
			t.Fatal(string(bytes))
		}
	}
}

func TestAnthropicIncompleteReply(t *testing.T) {
	wire := anthropicFixture(t, "tool_call")
	for _, stream := range []string{strings.Split(wire, "event: message_stop")[0], strings.Replace(wire, `"stop_reason":"tool_use"`, `"stop_reason":"end_turn"`, 1), strings.Replace(wire, `"stop_reason":"tool_use"`, `"stop_reason":"max_tokens"`, 1)} {
		m, err := readAnthropic(strings.NewReader(stream), nil, true)
		if err == nil || len(m.Calls) != 0 {
			t.Fatalf("returned executable calls: %v, %v", m, err)
		}
	}
}

func TestAnthropicPauseTurnWithholdsToolCall(t *testing.T) {
	wire := anthropicFixture(t, "tool_call")
	for _, stop := range []string{"pause_turn", "another_reason", "", "refusal"} {
		raw := strings.Replace(wire, `"stop_reason":"tool_use"`, `"stop_reason":"`+stop+`"`, 1)
		msg, err := readAnthropic(strings.NewReader(raw), nil, true)
		var retry *model.RetryFailure
		wantRetry := stop != "" && stop != "refusal"
		if len(msg.Calls) != 0 || err == nil || errors.As(err, &retry) != wantRetry || retry != nil && retry.Cause != "server" {
			t.Fatal(stop, msg, err)
		}
	}
}
