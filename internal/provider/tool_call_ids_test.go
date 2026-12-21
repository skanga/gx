package provider

import (
	"encoding/json"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/profile"
)

const readAlias = "fx_c216cab2de2e56d547b4e6340edfc11a16bd7a07_0"

func TestToolIDProjectionRequests(t *testing.T) {
	clients := []*Client{{Protocol: "chat"}, {Protocol: "codex"}, {Protocol: "grok"}, {Protocol: "gateway"}, {Protocol: "google"}}
	for _, protocol := range []string{"openai-responses", "anthropic-messages", "openai-chat-completions"} {
		clients = append(clients, &Client{Protocol: "local", Connection: &profile.ModProvider{Name: "local", Protocol: protocol, BaseURL: "http://fixture"}})
	}
	const id = "functions.read:0"
	history := []model.Message{{Role: "user", Content: "look"}, {Role: "assistant", Calls: []model.Call{{ID: id, Name: "read", Arguments: "{}"}}}, {Role: "tool", ToolCallID: id, Content: "result"}}
	for _, client := range clients {
		body, err := client.buildRequest("m", "binding", "", history, nil, nil)
		if err != nil {
			t.Fatal(client.Protocol, err)
		}
		wire, err := json.Marshal(body)
		if err != nil || strings.Count(string(wire), readAlias) != 2 || strings.Contains(string(wire), id) {
			t.Fatalf("%s: %s (%v)", client.Protocol, wire, err)
		}
	}
	if history[1].Calls[0].ID != id || history[2].ToolCallID != id {
		t.Fatal("changed stored identities")
	}
}

func TestFXToolIDProjection(t *testing.T) {
	c := Client{Protocol: "gateway"}
	call := func(id string) model.Message {
		return model.Message{Role: "assistant", Calls: []model.Call{{ID: id, Name: "read", Arguments: "{}"}}}
	}
	source := call("functions.read:0")
	result := model.Message{Role: "tool", ToolCallID: source.Calls[0].ID}
	alias1 := strings.TrimSuffix(readAlias, "0") + "1"
	reserved := call(readAlias)
	protected := source.Clone()
	protected.Gateway = &model.GatewayReplay{Model: "m"}
	hosted := source.Clone()
	hosted.Calls[0].HostedName = "search"
	for _, tc := range []struct {
		name           string
		history        []model.Message
		alias, problem string
	}{
		{"portable", []model.Message{call(strings.Repeat("x", 64))}, "", ""},
		{"ignore user fields", []model.Message{{Role: "user", Calls: []model.Call{{}}}}, "", ""},
		{"reused", []model.Message{source, result, source, result}, readAlias, ""},
		{"reserved portable", []model.Message{source, reserved}, alias1, ""},
		{"opaque collision", []model.Message{source, reserved, {Role: "assistant", Gateway: &model.GatewayReplay{Model: "m"}}}, "", "ProtectedToolCallId"},
		{"foreign replay", []model.Message{source, reserved, {Role: "assistant", Gateway: &model.GatewayReplay{Model: "other"}}}, alias1, ""},
		{"hosted alias collision", []model.Message{source, {Role: "assistant", Gateway: &model.GatewayReplay{Model: "m", Parts: []json.RawMessage{json.RawMessage(`{"type":"tool-call","toolCallId":"` + readAlias + `","providerExecuted":true}`)}}}}, "", "ProtectedToolCallId"},
		{"protected", []model.Message{protected, result}, "", ""},
		{"provider executed", []model.Message{hosted, result}, "", ""},
		{"conflicting ownership", []model.Message{protected, source}, "", "ProtectedToolCallId"},
		{"unpaired", []model.Message{result}, "", "InvalidToolCallId"},
		{"empty result", []model.Message{{Role: "tool"}}, "", "InvalidToolCallId"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			aliases, err := c.toolCallAliases(tc.history, "m", "binding")
			if tc.problem != "" {
				if err == nil || err != StreamDecodeError(tc.problem) {
					t.Fatalf("got %v", err)
				}
				return
			}
			if err != nil || aliases[source.Calls[0].ID] != tc.alias {
				t.Fatalf("got %v, %v", aliases, err)
			}
		})
	}
	for _, id := range []string{" ", "\t\n", "é", "a/b", strings.Repeat("x", 65), strings.Repeat("x", 256)} {
		aliases, err := c.toolCallAliases([]model.Message{call(id)}, "m", "")
		if err != nil || !portableToolID(aliases[id]) {
			t.Fatalf("alias for %q: %v (%v)", id, aliases, err)
		}
	}
}

func TestToolIDProjectionConflictingProvenance(t *testing.T) {
	local := model.Message{Role: "assistant", Calls: []model.Call{{ID: "native:0", Name: "example", Arguments: "{}"}}}
	hosted := local.Clone()
	hosted.Calls[0].ProviderExecuted = true
	result := model.Message{Role: "tool", ToolCallID: "native:0", Content: "done"}
	for _, p := range []string{"gateway", "codex", "grok", "chat", "google", "openai-responses", "anthropic-messages", "openai-chat-completions"} {
		c := Client{Protocol: p}
		switch p {
		case "openai-responses", "openai-chat-completions", "anthropic-messages":
			c.Protocol = "local"
			c.Connection = &profile.ModProvider{Name: "local", Protocol: p, BaseURL: "http://fixture"}
		}
		for _, history := range [][]model.Message{{local, result, hosted, result}, {hosted, result, local, result}} {
			_, err := c.buildRequest("fixture", "binding", "", history, nil, nil)
			want := StreamDecodeError("InvalidToolCallId")
			if p == "gateway" || p == "codex" || p == "grok" || p == "openai-responses" {
				want = "ProtectedToolCallId"
			}
			if err != want {
				t.Errorf("%s: got %v, want %s", p, err, want)
			}
		}
	}
}

func TestImportedRepeatedIDInProviderRequests(t *testing.T) {
	history := []model.Message{
		{Role: "user", Content: "run checks"},
		{Role: "assistant", Calls: []model.Call{{ID: "same", Name: "read", Arguments: "{}"}}},
		{Role: "tool", ToolCallID: "same", Content: "first result"},
		{Role: "assistant", Calls: []model.Call{{ID: "gx_call_1", ImportedID: "same", Name: "read", Arguments: "{}"}}},
		{Role: "tool", ToolCallID: "gx_call_1", Content: "second result"},
	}
	for _, protocol := range []string{"chat", "codex", "gateway"} {
		client := Client{Protocol: protocol}
		body, err := client.buildRequest("m", "binding", "", history, nil, nil)
		if err != nil {
			t.Fatal(protocol, err)
		}
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		wire := string(raw)
		if strings.Count(wire, `"same"`) != 4 || strings.Contains(wire, "gx_call_1") || !strings.Contains(wire, "first result") || !strings.Contains(wire, "second result") {
			t.Fatalf("%s: %s", protocol, wire)
		}
	}
	if history[3].Calls[0].ID != "gx_call_1" || history[4].ToolCallID != "gx_call_1" {
		t.Fatal("changed source history")
	}
}
