package session

import (
	"encoding/json"

	"gx/internal/model"
)

// FXCP execution schema 1 carries inline text results for completed tool batches.
type checkpointExecution struct {
	Version  int               `json:"schema_version"`
	Steps    []checkpointStep  `json:"tool_steps"`
	Files    []json.RawMessage `json:"files"`
	Steering []json.RawMessage `json:"steering,omitempty"`
}
type checkpointStep struct {
	Assistant *string            `json:"assistant"`
	Calls     []checkpointCall   `json:"tool_calls"`
	Results   []checkpointResult `json:"tool_results"`
	Replay    json.RawMessage    `json:"provider_replay,omitempty"`
}
type checkpointCall struct {
	ID             string  `json:"id"`
	Name           string  `json:"name"`
	Arguments      string  `json:"arguments_json"`
	ProviderResult *string `json:"provider_result"`
}
type checkpointResult struct {
	FilePresentation     *json.RawMessage  `json:"committed_file_presentation,omitempty"`
	CommandReplay        *json.RawMessage  `json:"command_output_replay,omitempty"`
	CommandPresentation  *json.RawMessage  `json:"command_process_presentation,omitempty"`
	TerminalPresentation *json.RawMessage  `json:"terminal_action_presentation,omitempty"`
	Images               []json.RawMessage `json:"tool_images,omitempty"`
	ImageHandle          *string           `json:"tool_image_handle,omitempty"`
	Feedback             []string          `json:"permission_feedback,omitempty"`
	Review               bool              `json:"review_feedback,omitempty"`

	ID          string  `json:"tool_call_id"`
	Name        string  `json:"tool_name"`
	Status      string  `json:"status"`
	Output      *string `json:"output"`
	Handle      *string `json:"output_handle"`
	Preview     *string `json:"preview"`
	OutputBytes int     `json:"output_bytes"`
	StoredBytes int     `json:"stored_output_bytes"`
	Truncated   bool    `json:"truncated"`
	Native      bool    `json:"provider_native"`
	Created     int64   `json:"created_at_ms"`
}

func hasProviderReplay(m *model.Message) bool {
	return m.Gateway != nil || m.Chat != nil || m.Codex != nil || m.Anthropic != nil || m.Gemini != nil
}

func checkpointBatch(request *model.Message, results []model.Message) (checkpointStep, error) {
	step := checkpointStep{Assistant: &request.Content}
	if request.Role != "assistant" || hasProviderReplay(request) || len(request.Calls) != len(results) {
		return step, unsupportedHistory
	}
	names := make(map[string]string, len(results))
	for _, c := range request.Calls {
		if c.ID == "" || c.Name == "" || names[c.ID] != "" || !json.Valid([]byte(c.Arguments)) || c.HostedName != "" || c.GatewayRepeatOf != "" || c.ArgumentError != "" {
			return step, unsupportedHistory
		}
		names[c.ID] = c.Name
		step.Calls = append(step.Calls, checkpointCall{ID: c.ID, Name: c.Name, Arguments: c.Arguments})
	}
	for i := range results {
		m := &results[i]
		name := names[m.ToolCallID]
		if name == "" || m.Role != "tool" || len(m.Images) > 0 || m.ToolImageHandle != "" || m.InterruptedTool {
			return step, unsupportedHistory
		}
		delete(names, m.ToolCallID)
		status := "success"
		if m.ToolFailed {
			status = "failure"
		}
		step.Results = append(step.Results, checkpointResult{ID: m.ToolCallID, Name: name, Status: status, Output: &m.Content, OutputBytes: len(m.Content), StoredBytes: len(m.Content), Created: m.SentAtMS})
	}
	return step, nil
}

func (step checkpointStep) messages(ops map[string]model.Call) ([]model.Message, []Operation, error) {
	if len(step.Replay) > 0 && string(step.Replay) != "null" {
		return nil, nil, unsupportedHistory
	}
	if len(step.Calls) == 0 || len(step.Calls) != len(step.Results) {
		return nil, nil, invalidCheckpoint
	}
	request := model.Message{Role: "assistant"}
	if step.Assistant != nil {
		request.Content = *step.Assistant
	}
	pending := make(map[string]model.Call, len(step.Calls))
	for _, c := range step.Calls {
		if c.ID == "" || c.Name == "" || ops[c.ID].ID != "" || !json.Valid([]byte(c.Arguments)) {
			return nil, nil, invalidCheckpoint
		}
		if c.ProviderResult != nil {
			return nil, nil, unsupportedHistory
		}
		call := model.Call{ID: c.ID, Name: c.Name, Arguments: c.Arguments}
		pending[c.ID], ops[c.ID] = call, call
		request.Calls = append(request.Calls, call)
	}
	msgs := []model.Message{request}
	var operations []Operation
	for _, r := range step.Results {
		call, ok := pending[r.ID]
		if !ok || r.Name != call.Name || r.Output == nil || (r.Status != "success" && r.Status != "failure") {
			return nil, nil, invalidCheckpoint
		}
		if r.FilePresentation != nil || r.CommandReplay != nil || r.CommandPresentation != nil || r.TerminalPresentation != nil {
			return nil, nil, unsupportedHistory
		}
		if r.Handle != nil || r.Truncated || r.Native || r.Review || len(r.Images)+len(r.Feedback) > 0 || r.ImageHandle != nil {
			return nil, nil, unsupportedHistory
		}
		if len(*r.Output) != r.StoredBytes || r.OutputBytes != r.StoredBytes {
			return nil, nil, invalidCheckpoint
		}
		delete(pending, r.ID)
		failed := r.Status == "failure"
		status := "completed"
		if failed {
			status = "error"
		}
		msgs = append(msgs, model.Message{Role: "tool", ToolCallID: r.ID, Content: *r.Output, ToolFailed: failed, SentAtMS: r.Created})
		operations = append(operations, Operation{Call: call, Status: status, Result: *r.Output})
	}
	return msgs, operations, nil
}
