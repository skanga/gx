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
	mixed := len(m.Calls) > 0
	if mixed {
		// The saved local results and final answer have already satisfied this continuation.
		stepReplay.Continue = false
		request.Content = m.Content
		request.Calls = append([]model.Call(nil), m.Calls...)
	}
	seen := make(map[string]bool, len(m.Calls))
	for _, c := range m.Calls {
		seen[c.ID] = true
	}
	pending := map[string]int{}
	for _, raw := range m.Gateway.Parts {
		var p struct {
			Type, ToolCallID, ToolName string
			Index                      *int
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
			seen[p.ToolCallID], pending[p.ToolCallID] = true, len(step.Calls)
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
		case "gx-local-call":
			if p.Index == nil || *p.Index < 0 || *p.Index >= len(m.Calls) {
				return m, nil, invalidCheckpoint
			}
			stepReplay.Parts = append(stepReplay.Parts, raw)
		case "reasoning", "custom":
			stepReplay.Parts = append(stepReplay.Parts, raw)
		default:
			if mixed {
				stepReplay.Parts = append(stepReplay.Parts, raw)
			} else {
				finalReplay.Parts = append(finalReplay.Parts, raw)
			}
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

// Convert checkpoint call references back into the representation used by the
// Gateway client. Local references index only the locally executed calls.
func restoreHostedParts(req *model.Message, hosted map[string]*string, results []checkpointResult) error {
	if req.Gateway == nil {
		return unsupportedHistory
	}
	localIndexes := make(map[string]int)
	var local []model.Call
	for _, c := range req.Calls {
		if _, native := hosted[c.ID]; !native {
			localIndexes[c.ID] = len(local)
			local = append(local, c)
		}
	}
	rendered := make(map[string]bool)
	for i, raw := range req.Gateway.Parts {
		var p struct {
			Type            string
			Index           int
			ProviderOptions json.RawMessage
		}
		if json.Unmarshal(raw, &p) != nil {
			return invalidCheckpoint
		}
		if p.Type != "gx-local-call" {
			continue
		}
		c := req.Calls[p.Index]
		wire := map[string]any{"type": "gx-local-call"}
		if idx, ok := localIndexes[c.ID]; ok {
			wire["index"] = idx
		} else {
			wire = map[string]any{"type": "tool-call", "toolCallId": c.ID, "toolName": c.Name, "input": json.RawMessage(c.Arguments), "providerExecuted": true}
			rendered[c.ID] = true
		}
		if p.ProviderOptions != nil {
			wire["providerOptions"] = p.ProviderOptions
		}
		req.Gateway.Parts[i], _ = json.Marshal(wire)
	}
	for _, r := range results {
		value, native := hosted[r.ID]
		if !native {
			continue
		}
		if !rendered[r.ID] {
			return invalidCheckpoint
		}
		if value == nil {
			value = r.Output
		}
		if value == nil || !json.Valid([]byte(*value)) {
			return unsupportedHistory
		}
		wire := map[string]any{"type": "tool-result", "toolCallId": r.ID, "toolName": r.Name, "output": map[string]any{"type": "json", "value": json.RawMessage(*value)}}
		b, _ := json.Marshal(wire)
		req.Gateway.Parts = append(req.Gateway.Parts, b)
	}
	req.Calls = local
	req.StandaloneResponse = len(local) == 0
	return nil
}
