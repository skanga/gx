package session

import (
	"encoding/json"
	"strings"

	"gx/internal/model"
)

type checkpointNote struct {
	model.BoundaryNote
	After *int `json:"after_tool_step_count"`
}

type checkpointExecution struct {
	Notes       *[]checkpointNote `json:"context_notes,omitempty"`
	Runtime     []string          `json:"runtime_context,omitempty"`
	Version     int               `json:"schema_version"`
	Steps       []checkpointStep  `json:"tool_steps"`
	Files       []json.RawMessage `json:"files"`
	TurnSummary *json.RawMessage  `json:"turn_summary"`
	Steering    []json.RawMessage `json:"steering"`
}
type checkpointStep struct {
	Assistant *string            `json:"assistant"`
	Calls     []checkpointCall   `json:"tool_calls"`
	Results   []checkpointResult `json:"tool_results"`
	Replay    json.RawMessage    `json:"provider_replay"`
}
type checkpointCall struct {
	ID             string  `json:"id"`
	Name           string  `json:"name"`
	Arguments      string  `json:"arguments_json"`
	ProviderResult *string `json:"provider_result"`
}
type checkpointResult struct {
	FilePresentation     *json.RawMessage  `json:"committed_file_presentation"`
	CommandReplay        *json.RawMessage  `json:"command_output_replay"`
	CommandPresentation  *json.RawMessage  `json:"command_process_presentation"`
	TerminalPresentation *json.RawMessage  `json:"terminal_action_presentation"`
	Images               []storedToolImage `json:"tool_images,omitempty"`
	ImageHandle          *string           `json:"tool_image_handle,omitempty"`
	Feedback             []string          `json:"permission_feedback"`
	Review               bool              `json:"review_feedback"`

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

func (s *Session) checkpointBatch(request *model.Message, results []model.Message) (checkpointStep, error) {
	step := checkpointStep{Assistant: &request.Content}
	if request.Role != "assistant" || len(request.Calls) != len(results) {
		return step, unsupportedHistory
	}
	_, hosted, err := splitHostedCheckpoint(*request)
	if err != nil {
		return step, err
	}
	if hosted != nil {
		step.Replay = hosted.Replay
	} else {
		step.Replay, err = encodeCheckpointReplay(request)
		if err != nil {
			return step, err
		}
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
		if name == "" || m.Role != "tool" || m.InterruptedTool {
			return step, unsupportedHistory
		}
		delete(names, m.ToolCallID)
		status := "success"
		if m.ToolFailed {
			status = "failure"
		}
		output := m.Content
		images := m.Images
		if m.ToolImageHandle != "" {
			// A portable checkpoint must carry the bytes from this session's store.
			images, err = s.loadToolImages(m.ToolImageHandle)
			if err != nil {
				return step, err
			}
			output = strings.TrimPrefix(output, imageResultNotice(m.ToolImageHandle))
		}
		result := checkpointResult{Feedback: []string{}, ID: m.ToolCallID, Name: name, Status: status, Output: &output, OutputBytes: len(output), StoredBytes: len(output), Created: m.SentAtMS}
		if len(images) > 0 {
			result.Images = storedToolImages(images)
			if _, err = unpackToolImages("", result.Images); err != nil {
				return step, err
			}
		}
		step.Results = append(step.Results, result)
	}
	if hosted != nil {
		step.Calls = append(step.Calls, hosted.Calls...)
		step.Results = append(step.Results, hosted.Results...)
	}
	return step, nil
}

func (step checkpointStep) messages(ops map[string]model.Call) ([]model.Message, []Operation, error) {
	if len(step.Calls) == 0 || len(step.Calls) != len(step.Results) {
		return nil, nil, invalidCheckpoint
	}
	hosted := map[string]*string{}
	for _, r := range step.Results {
		if r.Native {
			hosted[r.ID] = nil
		}
	}
	for _, c := range step.Calls {
		if c.ProviderResult != nil {
			hosted[c.ID] = c.ProviderResult
		}
	}
	request := model.Message{Role: "assistant"}
	if step.Assistant != nil {
		request.Content = *step.Assistant
	}
	pending := make(map[string]model.Call, len(step.Calls))
	for _, c := range step.Calls {
		_, native := hosted[c.ID]
		if c.ID == "" || c.Name == "" || pending[c.ID].ID != "" || (!native && ops[c.ID].ID != "") || !json.Valid([]byte(c.Arguments)) {
			return nil, nil, invalidCheckpoint
		}
		call := model.Call{ID: c.ID, Name: c.Name, Arguments: c.Arguments}
		pending[c.ID] = call
		if !native {
			ops[c.ID] = call
		}
		request.Calls = append(request.Calls, call)
	}
	if err := restoreCheckpointReplay(step.Replay, &request); err != nil {
		return nil, nil, err
	}
	if len(hosted) > 0 {
		if err := restoreHostedParts(&request, hosted, step.Results); err != nil {
			return nil, nil, err
		}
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
		if r.Handle != nil || r.Truncated || r.Review || len(r.Feedback) > 0 || r.ImageHandle != nil {
			return nil, nil, unsupportedHistory
		}
		if len(*r.Output) != r.StoredBytes || r.OutputBytes != r.StoredBytes {
			return nil, nil, invalidCheckpoint
		}
		delete(pending, r.ID)
		if _, native := hosted[r.ID]; native {
			if len(r.Images) > 0 {
				return nil, nil, unsupportedHistory
			}
			continue
		}
		failed := r.Status == "failure"
		status := "completed"
		if failed {
			status = "error"
		}
		msg := model.Message{Role: "tool", ToolCallID: r.ID, Content: *r.Output, ToolFailed: failed, SentAtMS: r.Created}
		if len(r.Images) > 0 {
			images, err := unpackToolImages("", r.Images)
			if err != nil {
				return nil, nil, invalidCheckpoint
			}
			msg.Images = images
		}
		msgs = append(msgs, msg)
		operations = append(operations, Operation{Call: call, Status: status, Result: *r.Output})
	}
	return msgs, operations, nil
}
