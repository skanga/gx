package session

import (
	"encoding/json"

	"gx/internal/model"
)

// fx projects a terminal provider response into a tool step (reasoning and
// calls) and an answer (text). Keep the provider-owned IDs on both sides.
func splitHostedCheckpoint(m model.Message) (model.Message, *checkpointStep, error) {
	if m.Gateway == nil {
		return m, nil, nil
	}
	finalReplay, stepReplay := *m.Gateway, *m.Gateway
	finalReplay.Parts, stepReplay.Parts = nil, nil
	request := model.Message{Role: "assistant", Gateway: &stepReplay}
	step := checkpointStep{}
	pending := map[string]int{}
	seen := map[string]bool{}
	for _, raw := range m.Gateway.Parts {
		var p struct {
			Type, ToolCallID, ToolName string
			ProviderExecuted           bool
			Input, ProviderOptions     json.RawMessage
			Output                     struct {
				Type  string
				Value json.RawMessage
			}
		}
		if json.Unmarshal(raw, &p) != nil {
			return m, nil, invalidCheckpoint
		}
		switch p.Type {
		case "tool-call":
			if !p.ProviderExecuted || p.ToolCallID == "" || p.ToolName == "" || seen[p.ToolCallID] || len(p.Input) == 0 {
				return m, nil, invalidCheckpoint
			}
			i := len(request.Calls)
			seen[p.ToolCallID], pending[p.ToolCallID] = true, i
			request.Calls = append(request.Calls, model.Call{ID: p.ToolCallID, Name: p.ToolName, Arguments: string(p.Input)})
			step.Calls = append(step.Calls, checkpointCall{ID: p.ToolCallID, Name: p.ToolName, Arguments: string(p.Input)})
			ref := map[string]any{"type": "gx-local-call", "index": i}
			if p.ProviderOptions != nil {
				ref["providerOptions"] = p.ProviderOptions
			}
			b, _ := json.Marshal(ref)
			stepReplay.Parts = append(stepReplay.Parts, b)
		case "tool-result":
			i, ok := pending[p.ToolCallID]
			if !ok || step.Calls[i].Name != p.ToolName || p.Output.Type != "json" || len(p.Output.Value) == 0 {
				return m, nil, invalidCheckpoint
			}
			delete(pending, p.ToolCallID)
			value := string(p.Output.Value)
			step.Calls[i].ProviderResult = &value
			status := "success"
			var kind struct{ Error struct{ Type string } }
			if json.Unmarshal(p.Output.Value, &kind) == nil && kind.Error.Type == "tool_execution_failed" {
				status = "failure"
			}
			step.Results = append(step.Results, checkpointResult{ID: p.ToolCallID, Name: p.ToolName, Status: status, Native: true, Output: &value, OutputBytes: len(value), StoredBytes: len(value), Feedback: []string{}})
		case "reasoning", "custom":
			stepReplay.Parts = append(stepReplay.Parts, raw)
		default:
			finalReplay.Parts = append(finalReplay.Parts, raw)
		}
	}
	if len(step.Calls) == 0 {
		return m, nil, nil
	}
	if len(pending) > 0 {
		return m, nil, unsupportedHistory
	}
	var err error
	step.Replay, err = encodeCheckpointReplay(&request)
	m.Gateway = &finalReplay
	return m, &step, err
}

// Reconstruct the completed Gateway exchange without exposing any of its
// calls to the agent's local tool dispatcher.
func (step checkpointStep) hostedMessage() (model.Message, error) {
	req := model.Message{Role: "assistant", StandaloneResponse: true}
	if step.Assistant != nil {
		req.Content = *step.Assistant
	}
	byID := map[string]int{}
	for i, c := range step.Calls {
		if _, dup := byID[c.ID]; dup || c.ID == "" || c.Name == "" || !json.Valid([]byte(c.Arguments)) {
			return req, invalidCheckpoint
		}
		byID[c.ID] = i
		req.Calls = append(req.Calls, model.Call{ID: c.ID, Name: c.Name, Arguments: c.Arguments})
	}
	if err := restoreCheckpointReplay(step.Replay, &req); err != nil {
		return req, err
	}
	if req.Gateway == nil {
		return req, unsupportedHistory
	}
	used := make([]bool, len(step.Calls))
	for i, raw := range req.Gateway.Parts {
		var p struct {
			Type            string
			Index           int
			ProviderOptions json.RawMessage
		}
		if json.Unmarshal(raw, &p) != nil {
			return req, invalidCheckpoint
		}
		if p.Type != "gx-local-call" {
			continue
		}
		c := step.Calls[p.Index]
		wire := map[string]any{"type": "tool-call", "toolCallId": c.ID, "toolName": c.Name, "input": json.RawMessage(c.Arguments), "providerExecuted": true}
		if p.ProviderOptions != nil {
			wire["providerOptions"] = p.ProviderOptions
		}
		req.Gateway.Parts[i], _ = json.Marshal(wire)
		used[p.Index] = true
	}
	for _, r := range step.Results {
		i, ok := byID[r.ID]
		if !ok || !used[i] || r.Name != step.Calls[i].Name || (r.Status != "success" && r.Status != "failure") {
			return req, invalidCheckpoint
		}
		delete(byID, r.ID)
		c := step.Calls[i]
		value := c.ProviderResult
		if value == nil && r.Native {
			value = r.Output
		}
		if value == nil || !json.Valid([]byte(*value)) || r.Handle != nil || r.Truncated || len(r.Images)+len(r.Feedback) > 0 || r.ImageHandle != nil || r.Review || r.CommandPresentation != nil || r.TerminalPresentation != nil || r.FilePresentation != nil || r.CommandReplay != nil {
			return req, unsupportedHistory
		}
		wire := map[string]any{"type": "tool-result", "toolCallId": c.ID, "toolName": c.Name, "output": map[string]any{"type": "json", "value": json.RawMessage(*value)}}
		b, _ := json.Marshal(wire)
		req.Gateway.Parts = append(req.Gateway.Parts, b)
	}
	req.Calls = nil
	return req, nil
}
