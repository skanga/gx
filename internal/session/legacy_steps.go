package session

import (
	"encoding/json"
	"slices"

	"gx/internal/jsonwire"
	"gx/internal/model"
)

type legacyToolCall struct {
	ID             string  `json:"call_id"`
	Name           string  `json:"tool_name"`
	Args           string  `json:"arguments_json"`
	Integrity      *string `json:"argument_integrity"`
	Provisional    *string `json:"provisional_id"`
	ProviderResult *string `json:"provider_result"`
	FinalIdentity  *string `json:"final_identity"`
	Provenance     *string `json:"provenance"`
}

func (c InspectCall) modelCall() model.Call {
	return model.Call{ID: c.ID, Name: c.Name, Arguments: c.Arguments, ProviderExecuted: c.providerExecuted}
}

func (s *InspectStep) addLegacyCall(data json.RawMessage) bool {
	var saved legacyToolCall
	if len(s.Results) != 0 || json.Unmarshal(data, &saved) != nil || saved.ID == "" || saved.Name == "" || saved.Args == "" {
		return false
	}
	for _, call := range s.Calls {
		if call.ID == saved.ID {
			return false
		}
	}
	if (saved.Integrity == nil || *saved.Integrity == "" || *saved.Integrity == "valid") && jsonwire.ExceedsDepth(saved.Args, 256) {
		saved.Args = "{}"
	}
	provider, _ := json.Marshal(saved.ProviderResult)
	s.Calls = append(s.Calls, InspectCall{ID: saved.ID, Name: saved.Name, Arguments: saved.Args, ProviderResult: provider, providerExecuted: saved.Provenance != nil && *saved.Provenance == "provider_executed"})
	return true
}

func (s *InspectStep) addLegacyResult(data json.RawMessage) bool {
	var saved struct {
		ID           string `json:"call_id"`
		Name         string `json:"tool_name"`
		Status       string
		Handle       string `json:"artifact_ref"`
		Stored       *int   `json:"stored_bytes"`
		Bytes        *int   `json:"output_bytes"`
		Completeness string
		Preview      *string
		InlineOutput *string         `json:"inline_output"`
		Review       bool            `json:"review_feedback"`
		Native       bool            `json:"provider_native"`
		Created      int64           `json:"created_at_ms"`
		Feedback     []string        `json:"permission_feedback"`
		Presentation json.RawMessage `json:"committed_file_presentation"`
	}
	if json.Unmarshal(data, &saved) != nil || (saved.Status != "success" && saved.Status != "failure") || saved.Handle == "" || saved.Stored == nil || *saved.Stored < 0 || saved.Created < 0 || !slices.Contains([]string{"complete", "partial", "unknown"}, saved.Completeness) {
		return false
	}
	if saved.Review && (saved.Native || saved.Status != "failure") {
		return false
	}
	if !slices.ContainsFunc(s.Calls, func(c InspectCall) bool { return c.ID == saved.ID && c.Name == saved.Name }) ||
		slices.ContainsFunc(s.Results, func(r InspectResult) bool { return r.ID == saved.ID }) {
		return false
	}
	if saved.Bytes == nil {
		saved.Bytes = saved.Stored
	}
	if *saved.Bytes < 0 {
		return false
	}
	if saved.Feedback == nil {
		saved.Feedback = []string{}
	}
	if string(saved.Presentation) == "null" {
		saved.Presentation = nil
	}
	m := &ResultMetadata{Handle: saved.Handle, Preview: saved.Preview, Truncated: saved.Completeness != "complete", ProviderNative: saved.Native, Created: saved.Created, Feedback: saved.Feedback, Presentation: saved.Presentation}
	r := InspectResult{ResultMetadata: m, ID: saved.ID, Name: saved.Name, Status: saved.Status, StoredBytes: *saved.Stored, OutputBytes: *saved.Bytes}
	if saved.Preview != nil {
		r.Output = *saved.Preview
	}
	if saved.InlineOutput != nil {
		r.Output = *saved.InlineOutput
	}
	s.Results = append(s.Results, r)
	return true
}

func (t *InspectTurn) finishLegacyStep(s *InspectStep) {
	s.Assistant = t.Assistant
	t.Assistant = nil
	if s.Calls == nil {
		s.Calls = []InspectCall{}
	}
	if s.Results == nil {
		s.Results = []InspectResult{}
	}
	t.Execution.Steps = append(t.Execution.Steps, *s)
	*s = InspectStep{}
}

// Legacy event files store a tool result as one typed record. Fields such as
// inline_output used by recovered checkpoints are absent from that format.
func normalizeLegacyToolResult(raw json.RawMessage) (json.RawMessage, bool) {
	var fields map[string]json.RawMessage
	if !jsonwire.Valid(raw) || !jsonwire.ValidWithinDepth(string(raw), 256) || json.Unmarshal(raw, &fields) != nil {
		return nil, false
	}
	for _, name := range []string{"call_id", "tool_name", "artifact_ref", "status", "stored_bytes", "completeness"} {
		if fields[name] == nil {
			return nil, false
		}
	}
	var native, review bool
	for key, v := range fields {
		isNull := string(v) == "null"
		switch key {
		case "call_id", "tool_name", "artifact_ref", "tool_image_handle", "command_replay_ref":
			if isNull && (key == "tool_image_handle" || key == "command_replay_ref") {
				continue
			}
			var id string
			if json.Unmarshal(v, &id) != nil || !validConversationIdentity(id) {
				return nil, false
			}
		case "status", "completeness":
			names := []string{"success", "failure"}
			if key == "completeness" {
				names = []string{"complete", "partial", "unknown"}
			}
			name, ok := legacyEnumName(v, names...)
			if !ok {
				return nil, false
			}
			fields[key], _ = json.Marshal(name)
		case "stored_bytes", "output_bytes", "command_replay_bytes":
			if isNull && key != "stored_bytes" {
				continue
			}
			n, err := legacyInteger(v, true)
			if err != nil {
				return nil, false
			}
			fields[key], _ = json.Marshal(n)
		case "created_at_ms":
			n, err := legacyTimestamp(v)
			if err != nil || n < 0 {
				return nil, false
			}
			fields[key], _ = json.Marshal(n)
		case "preview":
			var preview string
			if !isNull && (json.Unmarshal(v, &preview) != nil || len(preview) > 4096) {
				return nil, false
			}
		case "provider_native", "review_feedback":
			var flag bool
			if isNull || json.Unmarshal(v, &flag) != nil {
				return nil, false
			}
			if key == "provider_native" {
				native = flag
			} else {
				review = flag
			}
		case "permission_feedback":
			var notes []*string
			if json.Unmarshal(v, &notes) != nil || notes == nil {
				return nil, false
			}
			for _, note := range notes {
				if note == nil || len(*note) > 64<<20 {
					return nil, false
				}
			}
		case "committed_file_presentation", "command_process_presentation", "terminal_action_presentation":
			if !isNull && v[0] != '{' {
				return nil, false
			}
		default:
			return nil, false
		}
	}
	present := func(key string) bool { v := fields[key]; return v != nil && string(v) != "null" }
	if present("command_replay_ref") != present("command_replay_bytes") || review && (native || string(fields["status"]) != `"failure"`) {
		return nil, false
	}
	data, err := json.Marshal(fields)
	return data, err == nil
}
