package model

import (
	"bytes"
	"encoding/json"
)

// GatewayResult is the replay envelope for a provider-executed tool result.
type GatewayResult struct {
	Type       string `json:"type"`
	ToolCallID string `json:"toolCallId"`
	ToolName   string `json:"toolName"`
	Output     struct {
		Type  string          `json:"type"`
		Value json.RawMessage `json:"value"`
	} `json:"output"`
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
