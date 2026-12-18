package model

import (
	"bytes"
	"encoding/json"
)

// GatewayResult is the replay envelope for a provider-executed tool result.
type GatewayResult struct {
	Type       string              `json:"type"`
	ToolCallID string              `json:"toolCallId"`
	ToolName   string              `json:"toolName"`
	Output     GatewayResultOutput `json:"output"`
}

type GatewayResultOutput struct {
	Type  string          `json:"type"`
	Value json.RawMessage `json:"value"`
}

func (o GatewayResultOutput) Failed() bool {
	var status struct{ Error struct{ Type string } }
	return json.Unmarshal(o.Value, &status) == nil && status.Error.Type == "tool_execution_failed"
}

// ToolStatus keeps live and replayed hosted tool events consistent.
func (o GatewayResultOutput) ToolStatus() string {
	if o.Failed() {
		return "error"
	}
	return "completed"
}

func IsProviderSearchAlias(name string) bool {
	return name == "exa_search" || name == "parallel_search" || name == "perplexity_search"
}

// Strip storage indentation so the same output keeps its handle after a restart.
func ParseGatewayResult(raw json.RawMessage) (GatewayResult, string, bool) {
	var result GatewayResult
	if json.Unmarshal(raw, &result) != nil || result.Type != "tool-result" || result.Output.Type != "json" {
		return result, "", false
	}
	var compact bytes.Buffer
	if json.Compact(&compact, result.Output.Value) != nil {
		return result, "", false
	}
	return result, compact.String(), true
}

// RecoveredGatewayMessages projects the saved provider step as an assistant
// call followed by its tool results. Other models can use the same evidence
// while Gateway replays the reasoning and per-call signatures for its model.
func (m Message) RecoveredGatewayMessages() []Message {
	if m.Gateway == nil || len(m.Gateway.RecoveredIDs) == 0 {
		return nil
	}
	parts := m.Gateway.Parts
	replay := *m.Gateway
	replay.Parts, replay.RecoveredIDs = nil, nil
	m.Gateway = &replay
	messages := []Message{m}
	for _, raw := range parts {
		var part struct {
			Type, ToolCallID, ToolName string
			Input, ProviderOptions     json.RawMessage
		}
		if json.Unmarshal(raw, &part) != nil {
			continue
		}
		switch part.Type {
		case "tool-call":
			ref := struct {
				Type    string          `json:"type"`
				Index   int             `json:"index"`
				Options json.RawMessage `json:"providerOptions,omitempty"`
			}{"gx-local-call", len(messages[0].Calls), part.ProviderOptions}
			encoded, _ := json.Marshal(ref)
			replay.Parts = append(replay.Parts, encoded)
			messages[0].Calls = append(messages[0].Calls, Call{ID: part.ToolCallID, Name: part.ToolName, Arguments: string(part.Input), ProviderExecuted: true})
		case "tool-result":
			result, output, ok := ParseGatewayResult(raw)
			if !ok {
				continue
			}
			failed := result.Output.Failed()
			messages = append(messages, Message{Role: "tool", ToolCallID: result.ToolCallID, Content: output, ToolFailed: failed})
		default:
			replay.Parts = append(replay.Parts, raw)
		}
	}
	return messages
}
