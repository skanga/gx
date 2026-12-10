package session

import (
	"encoding/json"
	"strings"

	"gx/internal/jsonwire"
)

type inlineExecution struct {
	Version  *int                  `json:"schema_version"`
	Steps    []inlineExecutionStep `json:"tool_steps"`
	Steering []json.RawMessage
	Files    json.RawMessage
}

func (x *inlineExecution) fileEvidence() ([]FileEvidence, error) {
	if x.Files == nil {
		return []FileEvidence{}, nil
	}
	var rows []json.RawMessage
	if json.Unmarshal(x.Files, &rows) != nil || rows == nil {
		return nil, ErrInvalidSessionFormat
	}
	return decodeFileEvidence(rows, false)
}

type inlineExecutionStep struct {
	Assistant *string
	Calls     []InspectCall     `json:"tool_calls"`
	Results   []json.RawMessage `json:"tool_results"`
}

func (x *inlineExecution) replay(sink legacyEventSink) error {
	version := 1
	if x.Version != nil {
		version = *x.Version
	}
	if version < 1 || version > 3 {
		return ErrUnsupportedVersion
	}
	send := func(kind string, v any) error {
		data, err := json.Marshal(v)
		if err != nil {
			return err
		}
		return sink(0, kind, data)
	}
	steers := make([]InspectSteering, len(x.Steering))
	for i, raw := range x.Steering {
		var text *string
		s := &steers[i]
		if version < 3 {
			if json.Unmarshal(raw, &text) != nil || text == nil {
				return ErrInvalidSessionFormat
			}
			s.Text, s.After = *text, len(x.Steps)
		} else {
			var v struct {
				Text   *string
				Prefix *string `json:"assistant_prefix"`
				After  *int    `json:"after_tool_step_count"`
			}
			if json.Unmarshal(raw, &v) != nil || v.Text == nil || v.After == nil || *v.After < 0 || *v.After > len(x.Steps) || i > 0 && *v.After < steers[i-1].After {
				return ErrInvalidSessionFormat
			}
			s.Text, s.After, s.Prefix = *v.Text, *v.After, v.Prefix
		}
	}
	k := 0
	for i := 0; i <= len(x.Steps); i++ {
		for k < len(steers) && steers[k].After == i {
			s := steers[k]
			if s.Prefix != nil {
				if err := send("assistant", map[string]string{"text": *s.Prefix}); err != nil {
					return err
				}
			}
			if err := send("steering", map[string]string{"text": s.Text}); err != nil {
				return err
			}
			k++
		}
		if i == len(x.Steps) {
			break
		}
		if err := x.Steps[i].replay(version, send); err != nil {
			return err
		}
	}
	return nil
}

func (step inlineExecutionStep) replay(version int, send func(string, any) error) error {
	if len(step.Results) != len(step.Calls) {
		return ErrInvalidSessionFormat
	}
	if step.Assistant != nil {
		if err := send("assistant", map[string]any{"text": step.Assistant, "standalone_response": len(step.Calls) == 0}); err != nil {
			return err
		}
	}
	results := make([]map[string]any, len(step.Results))
	byID := make(map[string]map[string]any, len(results))
	for j, raw := range step.Results {
		var fields map[string]json.RawMessage
		if json.Unmarshal(raw, &fields) != nil || fields == nil {
			return ErrInvalidSessionFormat
		}
		for _, key := range []string{"preview", "output_handle"} {
			if fields[key] == nil {
				fields[key] = json.RawMessage("null")
			}
		}
		for _, key := range []string{"tool_call_id", "tool_name", "output", "preview"} {
			v := fields[key]
			if key == "preview" && string(v) == "null" {
				continue
			}
			if len(v) == 0 || v[0] != '"' {
				return ErrInvalidSessionFormat
			}
		}
		if version == 1 {
			fields["permission_feedback"] = json.RawMessage("[]")
		} else if v := fields["permission_feedback"]; len(v) == 0 || v[0] != '[' {
			return ErrInvalidSessionFormat
		}
		raw, err := json.Marshal(fields)
		if err != nil {
			return err
		}
		_, v, err := recoveryResult(raw, 2, false)
		if err != nil {
			return err
		}
		v["inline_output"] = fields["output"]
		v["preview"] = fields["preview"]
		id := v["call_id"].(string)
		if byID[id] != nil {
			return ErrInvalidSessionFormat
		}
		results[j], byID[id] = v, v
	}
	for _, c := range step.Calls {
		r := byID[c.ID]
		if r == nil || r["tool_name"] != c.Name {
			return ErrInvalidSessionFormat
		}
		delete(byID, c.ID)
		args := strings.TrimSpace(c.Arguments)
		switch {
		case !jsonwire.Valid([]byte(args)) || !jsonwire.ValidWithinDepth(args, 256):
			c.Arguments = "{}"
			name, _ := json.Marshal(c.Name)
			body := `{"error":{"type":"tool_execution_failed","tool_name":` + string(name) + `,"message":"Tool arguments were not valid JSON.","suggestion":"Reissue the tool call with complete valid JSON arguments matching the tool schema."}}`
			r["body"], r["inline_output"], r["preview"], r["artifact_ref"] = body, body, nil, ResultHandle(body)
			r["stored_bytes"], r["output_bytes"] = len(body), len(body)
			r["status"], r["provider_native"], r["completeness"] = "failure", false, "complete"
		case args[0] != '{' && (c.ProviderResult == nil || string(c.ProviderResult) == "null") && r["provider_native"] != true:
			c.Arguments = "{}"
		}
		if err := send("tool_call", map[string]any{"call_id": c.ID, "tool_name": c.Name, "arguments_json": c.Arguments, "provider_result": c.ProviderResult}); err != nil {
			return err
		}
	}
	for _, r := range results {
		if err := send("legacy_recovery_result", r); err != nil {
			return err
		}
	}
	return nil
}
