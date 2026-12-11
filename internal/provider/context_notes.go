package provider

import "gx/internal/model"

// carryContextNotes preserves the original saved messages and keeps updates
// in the conversation, attached to the step that observed them.
func carryContextNotes(messages []model.Message) []model.Message {
	var carried []model.Message
	for i, m := range messages {
		content := m.Content
		if m.Role == "tool" {
			m.Content = model.EscapeCarriedTags(content)
		}
		if carried == nil {
			if !m.RuntimeNote && m.Content == content {
				continue
			}
			carried = make([]model.Message, i, len(messages))
			copy(carried, messages[:i])
		}
		if m.RuntimeNote {
			last := len(carried) - 1
			if last >= 0 && (carried[last].Role == "tool" || carried[last].Role == "user") {
				if carried[last].Content != "" {
					carried[last].Content += "\n\n"
				}
				carried[last].Content += m.Content
				continue
			}
			m = model.Message{Role: "user", Content: m.Content}
		}
		carried = append(carried, m)
	}
	if carried == nil {
		return messages
	}
	return carried
}
