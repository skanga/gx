package acp

import (
	"encoding/base64"
	"encoding/json"
	"strings"

	"gx/internal/attachment"
	"gx/internal/model"
	"gx/internal/session"
)

type promptBlock struct {
	Type                      string
	Text                      *string
	Data, MimeType, SourceRef json.RawMessage
	Meta                      struct {
		FX struct{ Attachment, Stored json.RawMessage }
	} `json:"_meta"`
	Resource *struct {
		URI  string
		Text *string
	}
}

func (b promptBlock) image() (model.Image, *rpcError) {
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
	if b.Meta.FX.Attachment != nil {
		if b.Data != nil {
			return img, invalid
		}
		return img, &rpcError{-32602, "Image prompt blocks are not supported in this runtime"}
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
	if b.Meta.FX.Stored != nil {
		var name string
		if json.Unmarshal(b.Meta.FX.Stored, &name) != nil || len(name) != 64 || strings.Trim(name, "0123456789abcdef") != "" {
			return img, invalid
		}
	}
	img, err = attachment.ImageFromBytes("", data)
	if err != nil || img.MediaType != media {
		return model.Image{}, invalid
	}
	img.SourceRef = ref
	return img, nil
}
