package session

import (
	"encoding/json"
	"strings"

	"gx/internal/model"
)

const steeringOpen = "<user_steering>\nApply this live user update to the current task. Continue working unless the user asks you to stop, the task is complete, or a genuine blocker prevents progress.\n\n"
const steeringClose = "\n</user_steering>"

func projectSteering(m model.Message) string {
	text := m.Content
	if m.ChildMail || m.ApprovalFeedbackFor != "" {
		return text
	}
	if m.RestoredSteering {
		if body, ok := strings.CutPrefix(text, "<fx_recovery_prompt>\n"); ok {
			if body, ok = strings.CutSuffix(body, "\n</fx_recovery_prompt>"); ok {
				return body
			}
		}
		switch {
		case text == "" || text == resumeNotice || strings.HasPrefix(text, steeringOpen) && strings.HasSuffix(text, steeringClose):
			return text
		case strings.HasPrefix(text, "<parent_agent_steering>\n") && strings.HasSuffix(text, parentFeedbackClose):
			return text
		case strings.HasPrefix(text, childReportHeader), isQueuedAgentMessage(text):
			return text
		case strings.HasPrefix(text, parentFeedbackLabel):
			return "<parent_agent_steering>\n" + text + parentFeedbackClose
		}
	}
	return steeringOpen + text + steeringClose
}

func (e *checkpointExecution) addSteering(m model.Message, prefix string) error {
	if len(m.Images) > 0 || m.SkillContext != "" || m.RuntimeUpdate != "" || len(m.BoundaryNotes) > 0 {
		return unsupportedHistory
	}
	if m.ApprovalFeedbackFor != "" {
		if len(e.Steps) > 0 {
			for i := range e.Steps[len(e.Steps)-1].Results {
				result := &e.Steps[len(e.Steps)-1].Results[i]
				if result.ID == m.ApprovalFeedbackFor {
					result.Feedback = append(result.Feedback, m.Content)
					return nil
				}
			}
		}
		return unsupportedHistory
	}
	text := m.Content
	if m.ChildMail {
		switch {
		case strings.HasPrefix(text, parentFeedbackOpen) && strings.HasSuffix(text, parentFeedbackClose):
			text = strings.TrimSuffix(strings.TrimPrefix(text, "<parent_agent_steering>\n"), parentFeedbackClose)
		case strings.HasPrefix(text, childReportHeader), isQueuedAgentMessage(text):
		default:
			return unsupportedHistory
		}
	} else if !m.RestoredSteering {
		// A user can quote a saved parent frame or a recovery prompt. Keep
		// the user's outer envelope when bare text would change its sender.
		restored := m
		restored.RestoredSteering = true
		if projectSteering(restored) != projectSteering(m) {
			text = projectSteering(m)
		}
	}
	v := InspectSteering{Text: text, After: len(e.Steps)}
	if prefix != "" {
		v.Prefix = &prefix
	}
	raw, err := json.Marshal(v)
	if err == nil {
		e.Steering = append(e.Steering, raw)
	}
	return err
}

func (e checkpointExecution) steeringByStep() (map[int][]InspectSteering, error) {
	if len(e.Steering) == 0 {
		return nil, nil
	}
	if e.Version < 6 {
		return nil, invalidCheckpoint
	}
	out := make(map[int][]InspectSteering)
	prev := 0
	for _, raw := range e.Steering {
		v := InspectSteering{}
		if e.Version == 6 {
			text, ok := DecodeClientText(raw)
			if !ok {
				return nil, invalidCheckpoint
			}
			v.Text, v.After = text, len(e.Steps)
		} else {
			var fields map[string]json.RawMessage
			if json.Unmarshal(raw, &fields) != nil || !recoveryFields(fields, "text assistant_prefix after_tool_step_count") {
				return nil, invalidCheckpoint
			}
			var ok bool
			v.Text, ok = DecodeClientText(fields["text"])
			if !ok || string(fields["after_tool_step_count"]) == "null" || json.Unmarshal(fields["after_tool_step_count"], &v.After) != nil {
				return nil, invalidCheckpoint
			}
			if prefix := fields["assistant_prefix"]; string(prefix) != "null" {
				text, ok := DecodeClientText(prefix)
				if !ok {
					return nil, invalidCheckpoint
				}
				v.Prefix = &text
			}
		}
		if v.After < prev || v.After > len(e.Steps) {
			return nil, invalidCheckpoint
		}
		prev = v.After
		out[v.After] = append(out[v.After], v)
	}
	return out, nil
}

func appendCheckpointSteering(msgs []model.Message, steering []InspectSteering) []model.Message {
	for _, v := range steering {
		if v.Prefix != nil {
			msgs[len(msgs)-1].InterruptedReply = *v.Prefix
		}
		msgs = append(msgs, model.Message{Role: "steering", Content: v.Text, RestoredSteering: true})
	}
	return msgs
}
