package mcp

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"

	imagefile "gx/internal/attachment"
	"gx/internal/model"
)

type toolImageList struct {
	items        []model.Image
	encodedBytes int
}

// Validate media supplied by the server. Model calls also collect inline images.
// Shell calls pass a nil list because they only print the result.
func (l *toolImageList) add(raw json.RawMessage, kind string) error {
	var fields map[string]json.RawMessage
	invalid := errors.New("MCP tool returned invalid media content")
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return invalid
	}
	var im model.Image
	mime := fields["mimeType"]
	if mime != nil && (string(mime) == "null" || json.Unmarshal(mime, &im.MediaType) != nil || len(im.MediaType) > 4096) {
		return invalid
	}
	key := "data"
	maxBytes := 1 << 20
	switch kind {
	case "resource":
		key = "blob"
		var uri string
		if string(fields["uri"]) == "null" || json.Unmarshal(fields["uri"], &uri) != nil || len(uri) > 1<<20 || (fields[key] == nil) == (fields["text"] == nil) {
			return invalid
		}
		if fields[key] == nil {
			var text *string
			if json.Unmarshal(fields["text"], &text) != nil || text == nil || len(*text) > maxContentTextBytes {
				return invalid
			}
			return nil
		}
	case "image":
		maxBytes = imagefile.MaxEncodedImageBytes
		if ref := fields["sourceRef"]; ref != nil && l != nil {
			if _, err := commandJSON(ref); err != nil {
				return invalid
			}
			if json.Unmarshal(ref, &im.SourceRef) != nil || im.SourceRef == "" || len(im.SourceRef) > 512 || strings.IndexFunc(im.SourceRef, func(r rune) bool { return r < 32 || r == 127 }) >= 0 {
				return invalid
			}
		}
	}
	if kind != "resource" && mime == nil {
		return invalid
	}
	if string(fields[key]) == "null" || json.Unmarshal(fields[key], &im.Base64) != nil {
		return invalid
	}
	if len(im.Base64) > maxBytes {
		return errors.New("MCP tool media exceeds the item size limit")
	}
	if strings.ContainsAny(im.Base64, "\r\n") {
		return invalid
	}
	decoded, err := base64.StdEncoding.Strict().DecodeString(im.Base64)
	if err != nil {
		return invalid
	}
	if l == nil || kind == "audio" || !imagefile.SupportedImageType(im.MediaType) {
		return nil
	}
	if len(l.items) >= 8 || l.encodedBytes+len(im.Base64) > 8<<20 {
		return errors.New("MCP tool image limit exceeded")
	}
	if len(decoded) > 0 {
		if imagefile.MediaType(decoded) != im.MediaType {
			return invalid
		}
		im.Width, im.Height = imagefile.Dimensions(decoded, im.MediaType)
	} else if im.SourceRef == "" {
		return invalid
	}
	l.encodedBytes += len(im.Base64)
	l.items = append(l.items, im)
	return nil
}

// ReplayInlineMedia reads the envelope saved by gx versions that kept MCP
// media in the result text. Only the outbound copy of history is changed.
func ReplayInlineMedia(msg *model.Message, name string) {
	if len(msg.Images) > 0 || msg.ToolImageHandle != "" || !strings.HasPrefix(msg.Content, `{"server":`) || (!strings.Contains(msg.Content, `"data":`) && !strings.Contains(msg.Content, `"blob":`)) {
		return
	}
	var saved struct {
		Server, Tool string
		Result       map[string]json.RawMessage
	}
	raw, suffix, found := strings.Cut(msg.Content, "\n") // Older error results append the diagnostic on its own line.
	if json.Unmarshal([]byte(raw), &saved) != nil || saved.Tool != name || saved.Result == nil {
		return
	}
	var images toolImageList
	text, err := formatCallResult(Match{Name: name, Server: saved.Server}, saved.Result, &images)
	if err != nil && !errors.Is(err, errToolReported) {
		msg.Content = "Saved MCP result: " + err.Error()
		return
	}
	if found {
		text += "\n" + suffix
	}
	msg.Content, msg.Images = text, images.items
}
