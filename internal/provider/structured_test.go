package provider

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/profile"
)

func TestStructuredTurnOnConfiguredConnections(t *testing.T) {
	format := ResponseFormat{"vision_result", "One record per image", map[string]any{"type": "object"}}
	ans := `{"records":[]}`
	for _, protocol := range []string{"anthropic-messages", "openai-chat-completions", "openai-responses"} {
		t.Run(protocol, func(t *testing.T) {
			c := Client{Connection: &profile.ModProvider{Name: "local", Protocol: protocol, BaseURL: "http://localhost/v1"}}
			c.HTTP = localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, err := io.ReadAll(r.Body)
				if err != nil {
					t.Error(err)
					return
				}
				var body map[string]json.RawMessage
				if err = json.Unmarshal(raw, &body); err != nil {
					t.Error(err)
					return
				}
				if !strings.Contains(string(raw), "AQID") {
					t.Error("missing attached image")
					return
				}
				var spec struct {
					Name, Description, Type string
					Strict                  bool
					Schema                  map[string]any
					InputSchema             map[string]any `json:"input_schema"`
				}
				var wire string
				switch protocol {
				case "anthropic-messages":
					var tools []json.RawMessage
					var choice map[string]string
					if json.Unmarshal(body["tools"], &tools) != nil || len(tools) != 1 || json.Unmarshal(tools[0], &spec) != nil || json.Unmarshal(body["tool_choice"], &choice) != nil || choice["name"] != format.Name || choice["type"] != "tool" || spec.InputSchema["type"] != "object" {
						t.Error(string(raw))
						return
					}
					wire = structuredWire(format.Name, "tool_use")
				case "openai-chat-completions":
					var f struct {
						Type string
						Spec json.RawMessage `json:"json_schema"`
					}
					if json.Unmarshal(body["response_format"], &f) != nil || f.Type != "json_schema" || json.Unmarshal(f.Spec, &spec) != nil || spec.Schema["type"] != "object" {
						t.Error(string(raw))
						return
					}
					wire = events(`{"choices":[{"delta":{"content":"{\"records\":[]}"},"finish_reason":"stop"}]}`, "[DONE]")
				case "openai-responses":
					var f struct{ Format json.RawMessage }
					if json.Unmarshal(body["text"], &f) != nil || json.Unmarshal(f.Format, &spec) != nil || spec.Type != "json_schema" || !spec.Strict || spec.Schema["type"] != "object" {
						t.Error(string(raw))
						return
					}
					wire = events(`{"type":"response.completed","response":{"output":[{"type":"message","content":[{"type":"output_text","text":"{\"records\":[]}"}]}]}}`)
				}
				if spec.Name != format.Name || spec.Description != format.Description {
					t.Error(spec)
					return
				}
				io.WriteString(w, wire)
			}))
			msg, err := c.StructuredTurn(context.Background(), "example", []model.Message{{Role: "user", Content: "describe", Images: []model.Image{{MediaType: "image/png", Base64: "AQID"}}}}, format)
			if err != nil || len(msg.Calls) != 0 || msg.Content != ans {
				t.Fatal(msg, err)
			}
		})
	}
}

func structuredWire(name, stop string) string {
	return events(`{"type":"message_start","message":{}}`,
		`{"type":"content_block_start","index":0,"content_block":{"type":"text","text":"preface"}}`, `{"type":"content_block_stop","index":0}`,
		`{"type":"content_block_start","index":1,"content_block":{"type":"tool_use","name":"`+name+`","input":{}}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"{\"records\":"}}`,
		`{"type":"content_block_delta","index":1,"delta":{"type":"input_json_delta","partial_json":"[]}"}}`,
		`{"type":"content_block_stop","index":1}`, `{"type":"message_delta","delta":{"stop_reason":"`+stop+`"}}`, `{"type":"message_stop"}`)
}

func TestAnthropicStructuredCutAndFallback(t *testing.T) {
	format := ResponseFormat{Name: "vision_result"}
	cut := strings.Replace(structuredWire(format.Name, "max_tokens"), `"partial_json":"[]}"`, `"partial_json":"["`, 1)
	for _, tc := range []struct {
		wire, text string
		err        error
	}{
		{cut, `{"records":[`, model.ErrOutputLimit},
		{structuredWire("read_file", "tool_use"), "", errInvalid},
		{anthropicFixture(t, "text"), "Ok.", nil},
	} {
		msg, err := readAnthropicReply(strings.NewReader(tc.wire), func(s string) { t.Fatalf("unexpected stream text %q", s) }, false, &format, "example", context.Background(), nil, nil)
		if !errors.Is(err, tc.err) || msg.Content != tc.text || len(msg.Calls) > 0 {
			t.Fatal(msg, err)
		}
	}
}
