package acp

import (
	"bufio"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"

	"gx/internal/attachment"
	"gx/internal/model"
	"gx/internal/session"
)

type imageBatch map[uint32][]byte

// Embedded clients can prefix one ACP frame with a NUL, an image count,
// and a big-endian uint32 length followed by raw bytes for each image.
// With attachmentIds, each length is preceded by a positive uint32 ID.
// Otherwise references use zero-based indexes. Both expire after one frame.
func readImageBatch(r *bufio.Reader, named bool) (imageBatch, error) {
	marker, err := r.Peek(1)
	if err == io.EOF {
		return nil, nil
	}
	if err != nil || marker[0] != 0 {
		return nil, err
	}
	_, _ = r.ReadByte()
	count, err := r.ReadByte()
	if err != nil {
		return nil, err
	}
	if count == 0 || count > 8 {
		return nil, errors.New("invalid SDK attachment count")
	}
	images := make(imageBatch, count)
	var total uint32
	for i := range uint32(count) {
		id := i
		if named {
			if err := binary.Read(r, binary.BigEndian, &id); err != nil {
				return nil, err
			}
			if id == 0 || id > 0x7fffffff || images[id] != nil {
				return nil, errors.New("invalid SDK attachment ID")
			}
		}
		var length uint32
		if err := binary.Read(r, binary.BigEndian, &length); err != nil {
			return nil, err
		}
		if length == 0 || length > 5*1024*1024*3/4 || total+length > 6*1024*1024 {
			return nil, errors.New("invalid SDK attachment length")
		}
		total += length
		images[id] = make([]byte, length)
		if _, err := io.ReadFull(r, images[id]); err != nil {
			return nil, err
		}
	}
	return images, nil
}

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

func (b promptBlock) image(embedded bool, images imageBatch) (model.Image, *rpcError) {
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
	var data []byte
	if b.Attachment != nil {
		if b.Data != nil {
			return img, invalid
		}
		if len(images) == 0 {
			return img, &rpcError{-32602, "Image prompt blocks are not supported in this runtime"}
		}
		var index uint32
		if !embedded || string(b.Attachment) == "null" || json.Unmarshal(b.Attachment, &index) != nil {
			return img, invalid
		}
		data = images[index]
		if data == nil {
			return img, invalid
		}
		delete(images, index)
	}
	if data == nil && embedded && ref != "" && b.Data == nil && b.Stored == nil && attachment.SupportedImageType(media) {
		return model.Image{MediaType: media, SourceRef: ref}, nil
	}
	if data == nil {
		var encoded string
		if json.Unmarshal(b.Data, &encoded) != nil || encoded == "" || strings.ContainsAny(encoded, "\r\n") {
			return img, invalid
		}
		tooLarge := &rpcError{-32602, "Image prompt exceeds size limit"}
		if len(encoded) > base64.StdEncoding.EncodedLen(attachment.MaxImageBytes) {
			return img, tooLarge
		}
		var err error
		data, err = base64.StdEncoding.Strict().DecodeString(encoded)
		if err != nil {
			return img, invalid
		}
		if len(data) > attachment.MaxImageBytes {
			return img, tooLarge
		}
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
	img, err := attachment.ImageFromBytes("", data)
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
