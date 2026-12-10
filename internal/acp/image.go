package acp

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"strings"

	"gx/internal/attachment"
	"gx/internal/model"
	"gx/internal/session"
)

type promptBlock struct {
	Type, URI                 string
	Text                      *string
	Data, MimeType, SourceRef json.RawMessage
	Attachment, Stored        json.RawMessage
}

// fx ignores unknown blocks and malformed text fields, retaining usable
// content elsewhere in the same prompt. Image fields are validated together.
func (b *promptBlock) UnmarshalJSON(raw []byte) error {
	var fields map[string]json.RawMessage
	*b = promptBlock{}
	if json.Unmarshal(raw, &fields) != nil {
		return nil
	}
	_ = json.Unmarshal(fields["type"], &b.Type)
	switch b.Type {
	case "resource":
		var resource map[string]json.RawMessage
		if json.Unmarshal(fields["resource"], &resource) != nil {
			return nil
		}
		fields = resource
		_ = json.Unmarshal(fields["uri"], &b.URI)
		fallthrough
	case "text":
		var text string
		if value := fields["text"]; len(value) > 0 && value[0] == '"' && json.Unmarshal(value, &text) == nil {
			b.Text = &text
		}
	case "image":
		b.Data, b.MimeType, b.SourceRef = fields["data"], fields["mimeType"], fields["sourceRef"]
		var meta, fx map[string]json.RawMessage
		_ = json.Unmarshal(fields["_meta"], &meta)
		_ = json.Unmarshal(meta["fx"], &fx)
		b.Attachment, b.Stored = fx["attachment"], fx["stored"]
	}
	return nil
}

func (b promptBlock) image(embedded bool) (model.Image, *rpcError) {
	var img model.Image
	invalid := &rpcError{-32602, "Invalid image prompt block"}
	var media, ref string
	if json.Unmarshal(b.MimeType, &media) != nil || media == "" {
		return img, invalid
	}
	if b.SourceRef != nil {
		var ok bool
		ref, ok = session.DecodeClientText(b.SourceRef)
		if !ok || ref == "" || len(ref) > 512 || strings.IndexFunc(ref, func(r rune) bool { return r < 0x20 || r == 0x7f }) >= 0 {
			return img, invalid
		}
	}
	if b.Attachment != nil {
		if b.Data != nil {
			return img, invalid
		}
		return img, &rpcError{-32602, "Image prompt blocks are not supported in this runtime"}
	}
	if embedded && ref != "" && b.Data == nil && b.Stored == nil && attachment.SupportedImageType(media) {
		return model.Image{MediaType: media, SourceRef: ref}, nil
	}
	var encoded string
	if json.Unmarshal(b.Data, &encoded) != nil || encoded == "" || strings.ContainsAny(encoded, "\r\n") {
		return img, invalid
	}
	tooLarge := &rpcError{-32602, "Image prompt exceeds size limit"}
	if len(encoded) > base64.StdEncoding.EncodedLen(attachment.MaxImageBytes) {
		return img, tooLarge
	}
	data, err := base64.StdEncoding.Strict().DecodeString(encoded)
	if err != nil {
		return img, invalid
	}
	if len(data) > attachment.MaxImageBytes {
		return img, tooLarge
	}
	var name string
	if b.Stored != nil {
		if json.Unmarshal(b.Stored, &name) != nil || len(name) != 64 || strings.Trim(name, "0123456789abcdef") != "" {
			return img, invalid
		}
		if embedded {
			sum := sha256.Sum256(data)
			if name != hex.EncodeToString(sum[:]) {
				return img, invalid
			}
		}
	}
	img, err = attachment.ImageFromBytes("", data)
	if err != nil || img.MediaType != media {
		return model.Image{}, invalid
	}
	if embedded {
		img.StoredDigest = name
	}
	img.SourceRef = ref
	return img, nil
}

func imageWindow(raw json.RawMessage) (session.ImageWindow, *rpcError) {
	var disabled session.ImageWindow
	if raw == nil {
		return disabled, nil
	}
	var limits map[string]int
	invalid := &rpcError{-32602, "Invalid image window"}
	if json.Unmarshal(raw, &limits) != nil || limits == nil {
		return disabled, invalid
	}
	window := session.DefaultImageWindow()
	for key, limit := range limits {
		if limit <= 0 {
			return disabled, invalid
		}
		switch key {
		case "images":
			window.Images = min(window.Images, limit)
		case "bytes":
			window.Bytes = min(window.Bytes, limit)
		default:
			return disabled, invalid
		}
	}
	return window, nil
}
