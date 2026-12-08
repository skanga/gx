package provider

import (
	"encoding/base64"
	"fmt"
	"slices"
	"strings"

	"gx/internal/attachment"
	"gx/internal/model"
)

func hasToolImages(messages []model.Message) bool {
	return slices.ContainsFunc(messages, func(m model.Message) bool { return m.Role == "tool" && len(m.Images) > 0 })
}

// Apply model and request-wide limits to the outbound copy. A later request
// may use a different model or contain fewer images after compaction.
func projectRequestImages(messages []model.Message, supported *bool) []model.Message {
	maxDimension := attachment.RequestMaxDimension(imageCount(messages))
	var projected []model.Message
	for i, m := range messages {
		var kept []model.Image
		var notes strings.Builder
		for j, im := range m.Images {
			reason := ""
			if m.Role == "tool" && supported != nil && !*supported {
				reason = "[Tool image retained but not sent: this model does not accept image input. Select an image-capable model to inspect it.]"
			} else {
				reason = imageLimitNotice(im, j+1, m.Role == "tool", maxDimension)
			}
			if reason == "" {
				if kept != nil {
					kept = append(kept, im)
				}
				continue
			}
			if kept == nil {
				kept = make([]model.Image, j, len(m.Images))
				copy(kept, m.Images[:j])
			}
			notes.WriteString(reason)
			notes.WriteByte('\n')
		}
		if kept == nil {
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

func imageLimitNotice(im model.Image, ordinal int, tool bool, limit uint32) string {
	width, height := im.Width, im.Height
	oversize := len(im.Base64) > attachment.MaxEncodedImageBytes
	if width == 0 || height == 0 {
		// Older saved sessions predate the cached frame dimensions.
		encoded := im.Base64
		// PNG, GIF and WebP frame headers fit in 30 bytes. JPEG frame
		// dimensions may follow variable-length metadata segments.
		if im.MediaType != "image/jpeg" || oversize {
			encoded = encoded[:min(len(encoded), 40)]
		}
		data, err := base64.StdEncoding.DecodeString(encoded)
		if err == nil && attachment.MediaType(data) == im.MediaType {
			width, height = attachment.Dimensions(data, im.MediaType)
		}
	}
	if !oversize && width > 0 && height > 0 && width <= limit && height <= limit {
		return ""
	}
	if im.SourceRef != "" {
		return fmt.Sprintf("[Image was not sent. Host source reference: %q. Use an available host tool that accepts this reference to return a copy at most %d pixels per side and 5 MiB encoded. If that source is unavailable, ask for a smaller image.]", im.SourceRef, limit)
	}
	if tool {
		return fmt.Sprintf("[Tool image %s was not sent: this request permits at most %d per side and 5 MiB encoded per image. Save a smaller copy and read_file the copy.]", im.Name, limit)
	}
	id := im.ID
	if id == 0 {
		id = ordinal
	}
	reason := "its dimensions could not be verified."
	switch {
	case width > 0 && height > 0:
		reason = fmt.Sprintf("%s is %dx%d pixels. This request permits at most %d per side and 5 MiB encoded per image.", im.MediaType, width, height, limit)
	case oversize:
		reason = "it exceeds the 5 MiB encoded limit."
	}
	recovery := "Ask the user for a smaller copy."
	if im.SavedPath != "" {
		ext := map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/gif": ".gif", "image/webp": ".webp"}[im.MediaType]
		suffix := ""
		if ext != "" {
			suffix = " ending in " + ext
		}
		recovery = fmt.Sprintf("The original is saved at %q. Use an available image tool to save a smaller copy to a new file%s, then read_file the copy.", im.SavedPath, suffix)
	}
	return fmt.Sprintf("[Image #%d not sent: %s %s]", id, reason, recovery)
}
