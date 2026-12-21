package profile

import (
	"encoding/json"
	"os"
	"path/filepath"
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

func TestConfiguredTitleModel(t *testing.T) {
	for _, raw := range []string{`"small/title"`, "null", `""`, "7", `"bad\nmodel"`} {
		providers, problem := modProviders(json.RawMessage(`{"local":{"protocol":"openai-chat-completions","base_url":"http://localhost/v1","auth":{"type":"none"},"title_model":`+raw+`}}`), "")
		if raw == `"small/title"` {
			if problem != nil || len(providers) != 1 || providers[0].TitleModel != "small/title" {
				t.Fatal(providers, problem)
			}
		} else if problem == nil || !strings.Contains(*problem, "local.title_model") {
			t.Fatal(raw, problem)
		}
	}
}

func TestConfiguredTimeoutSettings(t *testing.T) {
	parse := func(raw string) ([]ModProvider, *string) {
		return modProviders(json.RawMessage(`{"local":{"protocol":"openai-responses","base_url":"http://localhost/v1","auth":{"type":"none"},"timeouts":`+raw+`}}`), "")
	}
	rows, problem := parse(`{"connect_ms":1,"first_response_ms":600000,"stall_ms":86400000}`)
	if problem != nil || len(rows) != 1 || rows[0].Timeouts != (ConnectionTimeouts{1, 600000, 86400000}) {
		t.Fatal(rows, problem)
	}
	for _, raw := range []string{`null`, `[]`, `{"connect_ms":0}`, `{"connect_ms":1,"connect_ms":2}`, `{"first_response_ms":-1}`, `{"stall_ms":86400001}`, `{"stall_ms":1.5}`, `{"stall_ms":"30s"}`, `{"stall_ms":null}`, `{"total_ms":1}`} {
		if _, problem := parse(raw); problem == nil || !strings.Contains(*problem, "local.timeouts") {
			t.Fatal(raw, problem)
		}
	}
}

func TestReservedGoogleSettingsKeepOtherConnections(t *testing.T) {
	root := t.TempDir()
	const settings = `{"providers":{"GoOgLe":42,"local":{"protocol":"openai-chat-completions","base_url":"https://local.invalid","auth":{"type":"none"}}}}`
	if err := os.WriteFile(filepath.Join(root, SettingsFile), []byte(settings), 0600); err != nil {
		t.Fatal(err)
	}
	connections, notes, release, err := ProviderConnections(root)
	defer release()
	if err != nil || len(connections) != 1 || connections[0].Name != "local" || len(notes) != 1 || !strings.Contains(notes[0], "providers.GoOgLe: google is now") {
		t.Fatal(connections, notes, err)
	}
	if _, problem := modProviders(json.RawMessage(`{"GoOgLe":{}}`), root); problem == nil {
		t.Fatal("mod accepted a reserved provider name")
	}
}
