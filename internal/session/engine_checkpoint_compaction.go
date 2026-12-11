package session

import (
	"encoding/json"
	"strings"

	"gx/internal/model"
)

type compactionCounts struct{ Removed, Count int }

// The checkpoint envelope contains a union of ordinary turns and compaction
// summaries. Use the same summary decoder as saved fx sessions.
func (t *checkpointTurn) UnmarshalJSON(b []byte) error {
	var tag struct{ Kind string }
	if err := json.Unmarshal(b, &tag); err != nil {
		return err
	}
	if tag.Kind == "compacted_summary" {
		summary, err := readInlineSummary(b)
		if err != nil {
			return err
		}
		*t = checkpointTurn{Kind: tag.Kind, CompactedSummary: summary}
		return nil
	}
	if tag.Kind == "interrupted" {
		var required struct {
			Assistant json.RawMessage
			ToolCall  json.RawMessage `json:"tool_call"`
		}
		if json.Unmarshal(b, &required) != nil || required.Assistant == nil || required.ToolCall == nil {
			return invalidCheckpoint
		}
		t.checkpointInterruption = &checkpointInterruption{}
	}
	type plain checkpointTurn
	return json.Unmarshal(b, (*plain)(t))
}

func portableCompaction(state snapshot) (*CompactedSummary, []model.Message, error) {
	last := len(state.Checkpoints) - 1
	c := state.Checkpoints[last]
	summary := &CompactedSummary{Compactions: last + 1}
	from := 0
	if last > 0 {
		prior := state.Checkpoints[last-1]
		from = prior.End
		if prior.WithinTurn {
			summary.Removed++
		}
	}
	for _, m := range state.Messages[from:c.End] {
		if m.Role == "user" {
			summary.Removed++
		}
	}
	if last > 0 && state.Checkpoints[0].FX != nil && state.Checkpoints[0].FX.PortableCounts != nil {
		summary.Compactions = state.Checkpoints[0].FX.PortableCounts.Count + last
	}
	retained := state.Messages[c.End:]
	if c.RuntimeUpdate != "" && (c.FX != nil || c.Gateway != nil && !c.WithinTurn) {
		return nil, nil, unsupportedHistory
	}
	if c.FX != nil {
		summary.Summary = c.Notes
		if counts := c.FX.PortableCounts; counts != nil {
			summary.Compactions, summary.Removed = counts.Count, counts.Removed
		}
		return summary, c.FX.retained(retained), nil
	}
	if c.WithinTurn {
		start := c.End - 1
		for start >= 0 && state.Messages[start].Role != "user" {
			start--
		}
		if start < 0 {
			return nil, nil, invalidCheckpoint
		}
		// The summary owns the frozen header. This prompt is replayed after
		// the summary, with the instructions observed at the cut.
		prompt := state.Messages[start]
		prompt.RuntimeBase, prompt.RuntimeBlocks, prompt.BoundaryNotes = "", nil, nil
		prompt.ToolboxMenu = nil
		if prompt.ToolboxNoted != nil && prompt.ToolboxNoted.CompactionCount != uint64(summary.Compactions) {
			prompt.ToolboxNoted = nil
		}
		if c.ToolboxChange != "" {
			prompt.BoundaryNotes = []model.BoundaryNote{{Text: c.ToolboxChange, Sources: []model.NoteSource{}}}
		}
		prompt.RuntimeUpdate = c.RuntimeUpdate
		retained = append([]model.Message{prompt}, retained...)
		summary.Removed--
	}
	var notes []string
	first := last
	for first > 0 && !state.Checkpoints[first].Folded {
		first--
	}
	for i := first; i <= last; i++ {
		for _, m := range renderCheckpoint(state, i, false) {
			if m.CompactionHandoff || state.Checkpoints[i].FX != nil {
				if m.ReplayFallback != "" {
					notes = append(notes, m.ReplayFallback)
				} else {
					notes = append(notes, m.Content)
				}
			}
		}
	}
	payload := map[string]any{"earlier": strings.Join(notes, "\n\n"), "saved": false}
	if c.ToolboxMenu != nil {
		payload["toolbox_menu"] = c.ToolboxMenu
	}
	runtime := c.RuntimeBase
	if !c.WithinTurn && c.RuntimeUpdate != "" {
		runtime = c.RuntimeUpdate
	}
	if runtime != "" {
		payload["runtime_context"] = []string{runtime}
	}
	if c.Gateway != nil {
		text := ""
		if len(c.Gateway.Parts) == 1 {
			var part struct{ Type, Text string }
			if json.Unmarshal(c.Gateway.Parts[0], &part) == nil && part.Type == "text" {
				text = part.Text
			}
		}
		m := model.Message{Content: text, Gateway: c.Gateway}
		parts, err := checkpointGatewayParts(&m)
		if err != nil {
			return nil, nil, err
		}
		kept := 0
		for _, m := range retained {
			if m.Role == "user" {
				kept++
			}
		}
		if c.KeptGatewayTurns != nil {
			kept = *c.KeptGatewayTurns
		}
		block := map[string]any{"provider": "gateway", "model": c.Gateway.Model, "text": text, "parts_json": string(parts), "kept_turns": kept}
		if c.RuntimeBase != "" {
			block["runtime_context"] = []string{c.RuntimeBase}
		}
		if c.Gateway.ReasoningAnchor != "" {
			block["reasoning_anchor"] = c.Gateway.ReasoningAnchor
		}
		payload["provider"] = block
	}
	b, err := json.Marshal(payload)
	if err != nil {
		return nil, nil, err
	}
	summary.Summary = "fx-compactor-v1\n" + string(b)
	return summary, retained, nil
}
