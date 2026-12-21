package provider

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"gx/internal/attachment"
	"gx/internal/model"
	"gx/internal/profile"
)

func hasToolImages(messages []model.Message) bool {
	return slices.ContainsFunc(messages, func(m model.Message) bool { return m.Role == "tool" && (len(m.Images) > 0 || m.ToolImageHandle != "") })
}

// Keep the stored tool result intact so a later model can inspect the image.
func projectToolImageRoute(messages []model.Message, supported *bool, fallback bool) []model.Message {
	if supported != nil && *supported {
		return messages
	}
	var notice string
	switch {
	case supported == nil:
		notice = "[Tool images were retained but not sent: gx could not confirm image input support for this model (the model is not listed in the model catalog, or the catalog is unavailable). This can recover later in the session, so a retry may succeed; otherwise ask the user to attach the image directly.]\n"
	case fallback:
		notice = "[Tool images were retained but not sent: this model receives image input through the vision tool, not inline. Call vision with the image file's local path to inspect it.]\n"
	default:
		notice = "[Tool images were retained but not sent: this model does not accept inline images and no vision fallback is available. Ask the user to attach the image directly or switch to a vision-capable model.]\n"
	}
	var out []model.Message
	for i, m := range messages {
		if m.Role != "tool" || (len(m.Images) == 0 && m.ToolImageHandle == "") {
			continue
		}
		if out == nil {
			out = slices.Clone(messages)
		}
		limit := m.ToolTextLimit
		if limit == 0 {
			limit = profile.DefaultToolBytes
		}
		prefix := notice[:min(uint64(len(notice)), limit)]
		n := min(uint64(len(m.Content)), limit-uint64(len(prefix)))
		for n > 0 && n < uint64(len(m.Content)) && !utf8.RuneStart(m.Content[n]) {
			n--
		}
		out[i].Images = nil
		out[i].Content = prefix + m.Content[:n]
	}
	if out == nil {
		return messages
	}
	return out
}

// Apply model and request-wide limits to the outbound copy. A later request
// may use a different model or contain fewer images after compaction.
func projectRequestImages(messages []model.Message) []model.Message {
	maxDimension := attachment.RequestMaxDimension(imageCount(messages))
	var projected []model.Message
	for i, m := range messages {
		var kept []model.Image
		var notes strings.Builder
		for j, im := range m.Images {
			reason := imageLimitNotice(im, j+1, m.Role == "tool", maxDimension)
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
	if im.Base64 != "" && !oversize && width > 0 && height > 0 && width <= limit && height <= limit {
		return ""
	}
	id := im.ID
	if id == 0 {
		id = ordinal
	}
	if im.SourceRef != "" {
		label, separator := fmt.Sprintf("Image #%d", id), ". This request"
		if tool {
			label, separator = "Image", "; this request"
		}
		detail := "its dimensions could not be verified."
		if im.Base64 == "" {
			detail = fmt.Sprintf("only a host source reference was supplied%s permits at most %d per side and 5 MiB encoded per image.", separator, limit)
		} else if width > 0 && height > 0 {
			detail = fmt.Sprintf("%s is %dx%d pixels%s permits at most %d per side and 5 MiB encoded per image.", im.MediaType, width, height, separator, limit)
		}
		ref, _ := json.Marshal(im.SourceRef)
		return fmt.Sprintf("[%s not sent: %s Host source reference: %s. Use an available host-provided tool that accepts this reference to make a new copy at most %d pixels per side and 5 MiB encoded, then return the copy as image data. If no suitable host tool or source is available, ask the user for a smaller image.]", label, detail, ref, limit)
	}
	if tool {
		return fmt.Sprintf("[Tool image %s was not sent: this request permits at most %d per side and 5 MiB encoded per image. Save a smaller copy and read_file the copy.]", im.Name, limit)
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
