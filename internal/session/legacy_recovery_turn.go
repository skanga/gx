package session

import (
	"encoding/json"
	"unicode/utf8"

	"gx/internal/jsonwire"
)

// A nil sink validates a discarded checkpoint without converting it to events.
func (r *legacyRecovery) replay(stamp int64, workID string, send legacyEventSink) error {
	if workID != "" && r.user["work_id"] == nil {
		r.user["work_id"], _ = json.Marshal(workID)
	}
	user, err := json.Marshal(r.user)
	if err != nil {
		return err
	}
	if send != nil {
		if err := send(stamp, "user", user); err != nil {
			return err
		}
	}
	if err := r.execution.replay(stamp, r.archivedV3, send); err != nil {
		return err
	}
	if send == nil {
		return nil
	}
	var partial *string
	if r.partial != "" || !r.archivedV3 {
		partial = &r.partial
	}
	data, err := json.Marshal(map[string]any{"reason": "failed", "partial_text": partial, "files": r.execution.Files, "turn_summary": r.execution.Summary})
	if err != nil {
		return err
	}
	return send(stamp, "interrupted", data)
}

func (x *recoveryExecution) replay(stamp int64, archived bool, send legacyEventSink) error {
	publish := send != nil && !archived
	if send == nil {
		send = func(int64, string, json.RawMessage) error { return nil }
	}
	emit := func(kind string, value any) error {
		data, err := json.Marshal(value)
		if err != nil {
			return err
		}
		return send(stamp, kind, data)
	}
	if x.Version >= 13 {
		if string(x.Menu) != "null" {
			if err := send(stamp, "toolbox_menu", x.Menu); err != nil {
				return err
			}
		}
		if string(x.Noted) != "null" {
			if err := send(stamp, "toolbox_noted", x.Noted); err != nil {
				return err
			}
		}
	}
	if x.Effort != nil || x.EffortUpdate != nil {
		if err := emit("turn_effort", map[string]any{"effort": x.Effort, "update": x.EffortUpdate}); err != nil {
			return err
		}
	}
	if x.Runtime != nil {
		if err := emit("runtime_context", map[string]any{"messages": x.Runtime}); err != nil {
			return err
		}
	}
	steering, note := 0, 0
	for i := 0; i <= len(x.Steps); i++ {
		for note < len(x.Notes) {
			n := x.Notes[note]
			if n.After == nil || *n.After < i || *n.After > len(x.Steps) || n.Sources == nil {
				return ErrInvalidSessionFormat
			}
			if *n.After != i {
				break
			}
			for _, source := range n.Sources {
				if source.Path == "" || source.Stamp == nil {
					return ErrInvalidSessionFormat
				}
			}
			text, err := recoveryText(n.Text)
			if err != nil {
				return err
			}
			if err = emit("context_note", map[string]any{"text": text, "sources": n.Sources}); err != nil {
				return err
			}
			note++
		}
		for steering < len(x.Steering) {
			var text, prefix json.RawMessage
			after := len(x.Steps)
			if x.Version == 6 {
				text = x.Steering[steering]
			} else {
				var v struct {
					Text   json.RawMessage
					Prefix json.RawMessage `json:"assistant_prefix"`
					After  *int            `json:"after_tool_step_count"`
				}
				if json.Unmarshal(x.Steering[steering], &v) != nil || v.After == nil || *v.After < i || *v.After > len(x.Steps) {
					return ErrInvalidSessionFormat
				}
				text, prefix, after = v.Text, v.Prefix, *v.After
			}
			if after != i {
				break
			}
			if prefix != nil && string(prefix) != "null" {
				s, err := recoveryText(prefix)
				if err != nil {
					return err
				}
				if err = emit("assistant", map[string]string{"text": s}); err != nil {
					return err
				}
			}
			s, err := recoveryText(text)
			if err != nil {
				return err
			}
			if err = emit("steering", map[string]string{"text": s}); err != nil {
				return err
			}
			steering++
		}
		if i == len(x.Steps) {
			break
		}
		step := x.Steps[i]
		if step.Calls == nil || step.Results == nil || len(step.Results) != len(step.Calls) {
			return ErrInvalidSessionFormat
		}
		var assistant string
		if string(step.Assistant) != "null" {
			s, err := recoveryText(step.Assistant)
			if err != nil {
				return err
			}
			assistant = s
		}
		if assistant != "" || (step.Replay != nil && string(step.Replay) != "null") || i > 0 && len(x.Steps[i-1].Calls) == 0 {
			if err := emit("assistant", map[string]any{"text": assistant, "provider_replay": step.Replay, "standalone_response": len(step.Calls) == 0}); err != nil {
				return err
			}
		}
		results := make([]map[string]any, len(step.Results))
		byID := make(map[string]map[string]any, len(results))
		var resultKind string
		for j, raw := range step.Results {
			kind, result, err := recoveryResult(raw, x.Version, archived)
			if err != nil {
				return legacyCheckpointReadError{"InvalidRecoveryCheckpoint", err}
			}
			if raw, ok := result["committed_file_presentation"].(json.RawMessage); ok && len(raw) > 0 && string(raw) != "null" {
				review, err := decodeCheckpointFileReview(raw, publish)
				if err == ErrInvalidSessionFormat {
					return legacyCheckpointReadError{"InvalidRecoveryCheckpoint", err}
				}
				if err != nil {
					return err
				}
				result["committed_file_presentation"] = review
			}
			id := result["call_id"].(string)
			if byID[id] != nil {
				return ErrInvalidSessionFormat
			}
			results[j], byID[id], resultKind = result, result, kind
		}
		for _, raw := range step.Calls {
			var fields map[string]json.RawMessage
			if json.Unmarshal(raw, &fields) != nil || len(fields) != 4 {
				return ErrInvalidSessionFormat
			}

			id, err := recoveryText(fields["id"])
			if err != nil {
				return err
			}
			name, err := recoveryText(fields["name"])
			if err != nil {
				return err
			}
			args, err := recoveryText(fields["arguments_json"])
			if err != nil {
				return err
			}
			var provider *string
			if rawProvider := fields["provider_result"]; string(rawProvider) != "null" {
				value, err := recoveryText(rawProvider)
				if err != nil {
					return err
				}
				provider = &value
			}
			result := byID[id]
			if result == nil || result["tool_name"] != name {
				return ErrInvalidSessionFormat
			}
			delete(byID, id)
			args = repairLegacyArguments(args, name, provider != nil, result)
			if err = emit("tool_call", map[string]any{"call_id": id, "tool_name": name, "arguments_json": args, "provider_result": provider}); err != nil {
				return err
			}
		}
		for _, result := range results {
			if err := emit(resultKind, result); err != nil {
				return err
			}
		}
	}
	return nil
}

// A result that v1 stored inside its checkpoint becomes a content-addressed
// result on conversion. A result already on disk keeps its original handle.
func recoveryResult(raw json.RawMessage, version int, archived bool) (string, map[string]any, error) {
	var r struct {
		ID           json.RawMessage `json:"tool_call_id"`
		Name         json.RawMessage `json:"tool_name"`
		Status       string
		Output       json.RawMessage
		Preview      json.RawMessage
		Handle       *string `json:"output_handle"`
		Stored       *int    `json:"stored_output_bytes"`
		Bytes        *int    `json:"output_bytes"`
		Native       *bool   `json:"provider_native"`
		Truncated    *bool
		Created      *int64                    `json:"created_at_ms"`
		Feedback     []jsonwire.DurableText    `json:"permission_feedback"`
		Presentation json.RawMessage           `json:"committed_file_presentation"`
		Replay       json.RawMessage           `json:"command_output_replay"`
		Process      *checkpointProcess        `json:"command_process_presentation"`
		Terminal     *checkpointTerminalAction `json:"terminal_action_presentation"`
		Images       []json.RawMessage         `json:"tool_images"`
		ImageHandle  *string                   `json:"tool_image_handle"`
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return "", nil, ErrInvalidSessionFormat
	}
	keys := "tool_call_id tool_name status output output_handle preview output_bytes stored_output_bytes truncated provider_native created_at_ms"
	if version >= 2 {
		keys += " permission_feedback"
	}
	if version >= 3 || (version == 2 && fields["committed_file_presentation"] != nil) {
		keys += " committed_file_presentation"
	}
	if version >= 3 {
		keys += " command_output_replay command_process_presentation"
	}
	if version >= 4 {
		keys += " terminal_action_presentation"
	}
	if version >= 8 && fields["tool_images"] != nil {
		keys += " tool_images"
	} else if version >= 8 && fields["tool_image_handle"] != nil {
		keys += " tool_image_handle"
	}
	if version >= 10 {
		keys += " review_feedback"
		switch string(fields["review_feedback"]) {
		case "true":
			if string(fields["status"]) != `"failure"` || string(fields["provider_native"]) != "false" {
				return "", nil, ErrInvalidSessionFormat
			}
		case "false":
		default:
			return "", nil, ErrInvalidSessionFormat
		}
	}
	if !recoveryFields(fields, keys) {
		return "", nil, ErrInvalidSessionFormat
	}
	if json.Unmarshal(raw, &r) != nil || r.Stored == nil || r.Bytes == nil || r.Native == nil || r.Truncated == nil || r.Created == nil {
		return "", nil, ErrInvalidSessionFormat
	}
	if *r.Stored < 0 || *r.Bytes < 0 || (r.Status != "success" && r.Status != "failure") || (version >= 2 && r.Feedback == nil) {
		return "", nil, ErrInvalidSessionFormat
	}
	id, err := recoveryText(r.ID)
	if err != nil {
		return "", nil, err
	}
	name, err := recoveryText(r.Name)
	if err != nil {
		return "", nil, err
	}
	var body jsonwire.DurableText
	if err := json.Unmarshal(r.Output, &body); err != nil {
		return "", nil, err
	}
	preview := body
	if string(r.Preview) != "null" {
		if err := json.Unmarshal(r.Preview, &preview); err != nil {
			return "", nil, err
		}
	} else if len(preview) > 4096 {
		n := 4096
		for n > 0 && !utf8.RuneStart(preview[n]) {
			n--
		}
		preview = preview[:n]
	}
	complete := "complete"
	if *r.Truncated {
		complete = "partial"
	}
	v := map[string]any{"call_id": id, "tool_name": name, "status": r.Status, "completeness": complete, "provider_native": *r.Native, "output_bytes": r.Bytes, "stored_bytes": r.Stored, "preview": preview, "created_at_ms": r.Created, "permission_feedback": r.Feedback, "committed_file_presentation": r.Presentation, "tool_image_handle": r.ImageHandle}
	if string(fields["review_feedback"]) == "true" {
		v["review_feedback"] = true
	}
	if r.Replay != nil && string(r.Replay) != "null" {
		var replay struct {
			Kind   string
			Handle json.RawMessage
			Bytes  *uint64 `json:"framed_bytes"`
		}
		if json.Unmarshal(r.Replay, &replay) != nil {
			return "", nil, ErrInvalidSessionFormat
		}
		switch replay.Kind {
		case "available":
			handle, err := recoveryText(replay.Handle)
			if err != nil || handle == "" || replay.Bytes == nil {
				return "", nil, ErrInvalidSessionFormat
			}
			v["command_replay_ref"], v["command_replay_bytes"] = handle, *replay.Bytes
		case "unavailable":
		default:
			return "", nil, ErrInvalidSessionFormat
		}
	}
	if len(r.Images) > 0 {
		if r.ImageHandle != nil {
			return "", nil, ErrInvalidSessionFormat
		}
		var pack []storedToolImage
		for _, raw := range r.Images {
			var image storedToolImage
			if err := json.Unmarshal(raw, &image); err != nil {
				return "", nil, err
			}
			pack = append(pack, image)
		}
		v["images"] = pack
	}
	if r.Handle != nil {
		v["artifact_ref"] = *r.Handle
	} else {
		v["artifact_ref"], v["stored_bytes"], v["body"] = ResultHandle(string(body)), len(body), body
	}
	if archived {
		v["original_preview"], v["original_output"] = r.Preview, body
		return "legacy_archived_result", v, nil
	}
	return "legacy_recovery_result", v, nil
}
