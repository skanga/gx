package session

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"

	"gx/internal/model"
)

type checkpointNote struct {
	model.BoundaryNote
	After *int `json:"after_tool_step_count"`
}

type checkpointExecution struct {
	ToolboxMenu  json.RawMessage   `json:"toolbox_menu,omitempty"`
	ToolboxNoted json.RawMessage   `json:"toolbox_noted,omitempty"`
	TurnEffort   json.RawMessage   `json:"turn_effort,omitempty"`
	EffortUpdate json.RawMessage   `json:"effort_update,omitempty"`
	Notes        *[]checkpointNote `json:"context_notes,omitempty"`
	Runtime      json.RawMessage   `json:"runtime_context,omitempty"`
	Version      int               `json:"schema_version"`
	Steps        []checkpointStep  `json:"tool_steps"`
	Files        []json.RawMessage `json:"files"`
	TurnSummary  *json.RawMessage  `json:"turn_summary"`
	Steering     []json.RawMessage `json:"steering"`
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
	FilePresentation     *json.RawMessage          `json:"committed_file_presentation"`
	CommandReplay        *checkpointOutputReplay   `json:"command_output_replay"`
	CommandPresentation  *checkpointProcess        `json:"command_process_presentation"`
	TerminalPresentation *checkpointTerminalAction `json:"terminal_action_presentation"`
	Images               []storedToolImage         `json:"tool_images,omitempty"`
	ImageHandle          *string                   `json:"tool_image_handle,omitempty"`
	Feedback             []string                  `json:"permission_feedback"`
	Review               bool                      `json:"review_feedback"`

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

func checkpointToolImages(images []model.Image, named bool) ([]storedToolImage, error) {
	pack := storedToolImages(images)
	if _, err := unpackToolImages("", pack, nil); err != nil {
		return nil, err
	}
	if !named {
		return pack, nil
	}
	for i, im := range images {
		if im.StoredDigest == "" {
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(im.Base64)
		sum := sha256.Sum256(raw)
		if err != nil || len(raw) == 0 || hex.EncodeToString(sum[:]) != im.StoredDigest {
			return nil, invalidCheckpoint
		}
		size := len(raw)
		pack[i].Data = nil
		pack[i].Ref, pack[i].Size = im.StoredDigest, &size
	}
	return pack, nil
}

func (s *Session) checkpointBatch(request *model.Message, results []model.Message, operations map[string]Operation, namedImages bool) (checkpointStep, error) {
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
		result := checkpointResult{Feedback: []string{}, Review: m.ReviewFeedback, ID: m.ToolCallID, Name: name, Status: status, Output: &output, OutputBytes: len(output), StoredBytes: len(output), Created: m.SentAtMS}
		op := operations[m.ToolCallID]
		if saved := op.CheckpointCommand; saved != nil {
			result.CommandReplay, result.CommandPresentation, result.TerminalPresentation = saved.Replay, saved.Process, saved.Terminal
			result.OutputBytes, result.StoredBytes = saved.OutputBytes, saved.StoredBytes
			result.Truncated, result.Preview = saved.Truncated, saved.Preview
		} else {
			result.CommandPresentation = processPresentation(op.CommandResult)
			if op.CommandResult != nil && op.CommandResult.OutputFile != nil {
				result.CommandReplay = &checkpointOutputReplay{Kind: "unavailable"}
			}
		}
		review, err := op.fileReview()
		if err != nil {
			return step, err
		}
		if review != nil {
			result.FilePresentation = &review
		}
		if len(images) > 0 {
			result.Images, err = checkpointToolImages(images, namedImages)
			if err != nil {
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

func (step checkpointStep) messages(ops map[string]model.Call, resolver *checkpointImageResolver) ([]model.Message, []Operation, error) {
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
		if r.FilePresentation != nil && !validCheckpointFileReview(*r.FilePresentation) {
			return nil, nil, invalidCheckpoint
		}
		_, native := hosted[r.ID]
		if r.Review && (native || r.Status != "failure") {
			return nil, nil, invalidCheckpoint
		}
		isCommand := r.CommandReplay != nil || r.CommandPresentation != nil || r.TerminalPresentation != nil
		if !isCommand && (r.Truncated || r.Preview != nil || r.OutputBytes != len(*r.Output) || r.StoredBytes != len(*r.Output)) {
			// A successful command can have stream byte counts but no exit annotation.
			c := checkpointCall{Name: call.Name, Arguments: call.Arguments}
			isCommand = c.isCapturedCommand()
		}
		if r.Handle != nil || r.Truncated && !isCommand || r.ImageHandle != nil {
			return nil, nil, unsupportedHistory
		}
		if r.StoredBytes < 0 || r.OutputBytes < 0 || !isCommand && (len(*r.Output) != r.StoredBytes || r.OutputBytes != r.StoredBytes) {
			return nil, nil, invalidCheckpoint
		}
		delete(pending, r.ID)
		if native {
			if len(r.Images) > 0 || len(r.Feedback) > 0 || r.FilePresentation != nil || isCommand {
				return nil, nil, unsupportedHistory
			}
			continue
		}
		failed := r.Status == "failure"
		status := "completed"
		if failed {
			status = "error"
			if *r.Output == DeferredForInstructions {
				status = "deferred"
			}
		}
		msg := model.Message{Role: "tool", ToolCallID: r.ID, Content: *r.Output, ToolFailed: failed, ReviewFeedback: r.Review, SentAtMS: r.Created}
		if len(r.Images) > 0 {
			images, err := unpackToolImages("", r.Images, resolver)
			if err != nil {
				return nil, nil, invalidCheckpoint
			}
			msg.Images = images
		}
		msgs = append(msgs, msg)
		op := Operation{Call: call, Status: status, Result: *r.Output}
		if isCommand {
			op.CheckpointCommand = &checkpointCommandDetails{Terminal: r.TerminalPresentation, Replay: r.CommandReplay, Process: r.CommandPresentation, Preview: r.Preview, Truncated: r.Truncated, OutputBytes: r.OutputBytes, StoredBytes: r.StoredBytes}
		}
		if r.FilePresentation != nil {
			op.CheckpointFileReview = *r.FilePresentation
		}
		operations = append(operations, op)
	}
	for _, r := range step.Results {
		msgs = appendResultFeedback(msgs, r.ID, r.Feedback, r.Created)
	}
	return msgs, operations, nil
}

func checkpointEffort(label string) (json.RawMessage, error) {
	if label == "" {
		return json.RawMessage("null"), nil
	}
	value, err := model.ParseEffort(label)
	if err != nil {
		return nil, unsupportedHistory
	}
	return json.Marshal(value)
}

func (e *checkpointExecution) saveTurnSettings(m *model.Message) error {
	if m.ToolboxMenu == nil && m.ToolboxNoted == nil && m.TurnEffort == "" && m.EffortUpdate == "" {
		return nil
	}
	e.Version = 13
	if e.Notes == nil {
		e.Notes = &[]checkpointNote{}
	}
	if e.Runtime == nil {
		e.Runtime = json.RawMessage("null")
	}
	e.ToolboxMenu, _ = json.Marshal(m.ToolboxMenu)
	e.ToolboxNoted, _ = json.Marshal(m.ToolboxNoted)
	if m.TurnEffort == "" && m.EffortUpdate == "" {
		return nil
	}
	e.Version = 14
	var err error
	if e.TurnEffort, err = checkpointEffort(m.TurnEffort); err != nil {
		return err
	}
	e.EffortUpdate, err = checkpointEffort(m.EffortUpdate)
	return err
}

func readToolboxRecord(raw json.RawMessage, keys string, dst any) error {
	if string(raw) == "null" {
		return nil
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || !recoveryFields(fields, keys) {
		return invalidCheckpoint
	}
	for _, field := range fields {
		if string(field) == "null" {
			return invalidCheckpoint
		}
	}
	if json.Unmarshal(raw, dst) != nil {
		return invalidCheckpoint
	}
	return nil
}

func readToolboxMenu(raw json.RawMessage) (*model.ToolboxMenu, error) {
	var stored *struct {
		Text        json.RawMessage `json:"text"`
		EntriesHash uint64          `json:"entries_hash"`
	}
	if err := readToolboxRecord(raw, "text entries_hash", &stored); err != nil || stored == nil {
		return nil, err
	}
	text, err := recoveryText(stored.Text)
	if err != nil {
		return nil, invalidCheckpoint
	}
	return &model.ToolboxMenu{Text: text, EntriesHash: stored.EntriesHash}, nil
}

func readCheckpointEffort(raw json.RawMessage) (string, error) {
	if string(raw) == "null" {
		return "", nil
	}
	var label string
	if json.Unmarshal(raw, &label) != nil {
		return "", invalidCheckpoint
	}
	value, err := model.ParseEffort(label)
	if err != nil {
		return "", invalidCheckpoint
	}
	return value, nil
}

func (e *checkpointExecution) restoreTurnSettings(m *model.Message) error {
	if e.Version < 13 && (e.ToolboxMenu != nil || e.ToolboxNoted != nil) || e.Version < 14 && (e.TurnEffort != nil || e.EffortUpdate != nil) {
		return invalidCheckpoint
	}
	if e.Version < 13 {
		return nil
	}
	var err error
	if m.ToolboxMenu, err = readToolboxMenu(e.ToolboxMenu); err != nil {
		return err
	}
	if err := readToolboxRecord(e.ToolboxNoted, "entries_hash compaction_count", &m.ToolboxNoted); err != nil {
		return err
	}
	if e.Version < 14 {
		return nil
	}
	if m.TurnEffort, err = readCheckpointEffort(e.TurnEffort); err != nil {
		return err
	}
	if m.EffortUpdate, err = readCheckpointEffort(e.EffortUpdate); err != nil {
		return err
	}
	if m.TurnEffort == "" && m.EffortUpdate == "" {
		return invalidCheckpoint
	}
	return nil
}
