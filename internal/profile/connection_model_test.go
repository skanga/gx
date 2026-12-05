package profile

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestConnectionModelOverrides(t *testing.T) {
	base, err := parseConnectionModel("openai-responses", json.RawMessage(`{"supports_vision":true,"max_output_tokens":1024,"request":{"temperature":0.2},"reasoning_efforts":{"low":{}}}`), ConnectionModel{})
	if err != nil {
		t.Fatal(err)
	}
	model, err := parseConnectionModel("openai-responses", json.RawMessage(`{"supports_vision":false,"request":{},"reasoning_efforts":{}}`), base)
	if err != nil || !*base.Vision || *model.Vision || len(model.Request) != 0 || len(model.Efforts) != 0 || model.MaxOutputTokens != 1024 {
		t.Fatal(base, model, err)
	}
	for _, test := range []struct{ protocol, raw string }{
		{"openai-responses", `{"request":{"input":[]}}`},
		{"openai-chat-completions", `{"reasoning_efforts":{"high":{"stream_options":{}}}}`},
		{"anthropic-messages", `{"request":{"system":"x"}}`},
		{"openai-chat-completions", `{"request":{"nested":{"x":null,"x":1}}}`},
		{"openai-chat-completions", `{"request":{"x":` + strings.Repeat("[", 17) + "0" + strings.Repeat("]", 17) + "}}"},
		{"openai-chat-completions", `{"request":{"x":"` + strings.Repeat("y", 16384) + `"}}`},
		{"openai-responses", `{"reasoning_efforts":{"Default":{}}}`},
		{"openai-responses", `{"output_limit_field":"max_tokens"}`},
		{"openai-responses", `{"context_window":128,"max_output_tokens":128}`},
	} {
		if _, err := parseConnectionModel(test.protocol, json.RawMessage(test.raw), ConnectionModel{}); err == nil {
			t.Fatalf("accepted %.100s", test.raw)
		}
	}
}

func TestConfiguredVisionModel(t *testing.T) {
	for _, raw := range []string{`"vision/small"`, "null", `""`, "7", `"bad\nmodel"`} {
		providers, err := modProviders(json.RawMessage(`{"local":{"protocol":"anthropic-messages","base_url":"http://localhost/v1","auth":{"type":"none"},"vision_model":`+raw+`}}`), "")
		if raw == `"vision/small"` {
			if err != nil || len(providers) != 1 || providers[0].VisionModel != "vision/small" {
				t.Fatal(providers, err)
			}
		} else if err == nil {
			t.Fatal(raw)
		}
	}
}
