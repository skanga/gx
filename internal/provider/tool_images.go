package provider

import (
	"fmt"
	"slices"
	"strings"

	"gx/internal/model"
)

func hasToolImages(messages []model.Message) bool {
	return slices.ContainsFunc(messages, func(m model.Message) bool { return m.Role == "tool" && len(m.Images) > 0 })
}

// Apply model and request-wide limits to the outbound copy. A later request
// may use a different model or contain fewer images after compaction.
func projectToolImages(messages []model.Message, supported *bool) []model.Message {
	count := 0
	for _, m := range messages {
		count += len(m.Images)
	}
	if count <= 20 && (supported == nil || *supported) {
		return messages
	}
	var projected []model.Message
	for i, m := range messages {
		if m.Role != "tool" || len(m.Images) == 0 {
			continue
		}
		var kept []model.Image
		var notes strings.Builder
		for _, im := range m.Images {
			switch {
			case supported != nil && !*supported:
				notes.WriteString("[Tool image retained but not sent: this model does not accept image input. Select an image-capable model to inspect it.]\n")
			case count > 20 && (im.Width > 2000 || im.Height > 2000):
				fmt.Fprintf(&notes, "[Tool image %s was not sent: this request permits at most 2000 per side. Save a smaller copy and read_file the copy.]\n", im.Name)
			default:
				kept = append(kept, im)
			}
		}
		if notes.Len() == 0 {
			continue
		}
		if projected == nil {
			projected = slices.Clone(messages)
		}
		projected[i].Images = kept
		projected[i].Content = notes.String() + m.Content
	}
	if projected != nil {
		return projected
	}
	return messages
}
