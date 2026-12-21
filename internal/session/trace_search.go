package session

import (
	"encoding/json"
	"slices"

	"gx/internal/model"
)

// fx emits only the status of the last 64 provider-run searches in the
// retained conversation. No provider ID, name, query, or result is exported.
func traceProviderSearches(state snapshot) []string {
	messages := state.Messages
	if n := len(state.Checkpoints); n > 0 {
		cp := state.Checkpoints[n-1]
		messages = messages[cp.End:]
		if cp.FX != nil {
			messages = cp.FX.retained(messages)
		}
	}
	var searches []string
	outcomes := map[string]string{}
	hosted := map[string]bool{}
	for _, op := range state.Operations {
		if !model.IsProviderSearchAlias(op.Call.Name) || !op.providerExecuted() {
			continue
		}
		hosted[op.Call.ID] = true
		switch op.Status {
		case "completed", "success":
			outcomes[op.Call.ID] = "ok"
		case "error", "denied", "invalid":
			outcomes[op.Call.ID] = "err"
		default:
			outcomes[op.Call.ID] = "pending"
		}
	}
	add := func(id string) {
		status := outcomes[id]
		if status == "" {
			status = "pending"
		}
		searches = append(searches, status)
		delete(outcomes, id)
	}
	for i := len(messages) - 1; i >= 0 && len(searches) < 64; i-- {
		m := &messages[i]
		if m.Role == "tool" {
			if _, known := outcomes[m.ToolCallID]; !known {
				if m.ToolFailed {
					outcomes[m.ToolCallID] = "err"
				} else {
					outcomes[m.ToolCallID] = "ok"
				}
			}
			continue
		}
		if m.Role != "assistant" {
			continue
		}
		if m.Gateway != nil {
			for j := len(m.Gateway.Parts) - 1; j >= 0 && len(searches) < 64; j-- {
				var part struct {
					Type, ToolCallID, ToolName string
					ProviderExecuted           bool
					Output                     model.GatewayResultOutput
				}
				if json.Unmarshal(m.Gateway.Parts[j], &part) != nil || !model.IsProviderSearchAlias(part.ToolName) {
					continue
				}
				switch part.Type {
				case "tool-call":
					if part.ProviderExecuted {
						add(part.ToolCallID)
					}
				case "tool-result":
					if part.Output.Failed() {
						outcomes[part.ToolCallID] = "err"
					} else {
						outcomes[part.ToolCallID] = "ok"
					}
				}
			}
		}
		for j := len(m.Calls) - 1; j >= 0 && len(searches) < 64; j-- {
			c := m.Calls[j]
			if (c.ProviderExecuted || hosted[c.ID]) && model.IsProviderSearchAlias(c.Name) {
				add(c.ID)
			}
		}
	}
	slices.Reverse(searches)
	return searches
}

func (op Operation) providerExecuted() bool {
	l := op.Legacy
	return op.Call.ProviderExecuted || l != nil && (l.ResultMetadata != nil && l.ProviderNative || len(l.ProviderResult) > 0 && string(l.ProviderResult) != "null")
}
