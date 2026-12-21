package session

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gx/internal/attachment"
	"gx/internal/jsonwire"
	"gx/internal/model"
)

type savedImageRef string

func (r *savedImageRef) UnmarshalJSON(raw []byte) error {
	if string(raw) == "null" {
		*r = ""
		return nil
	}
	value, ok := DecodeClientText(raw)
	if !ok || value == "" || len(value) > 512 || strings.IndexFunc(value, func(c rune) bool { return c < 0x20 || c == 0x7f }) >= 0 {
		return ErrInvalidSessionFormat
	}
	*r = savedImageRef(value)
	return nil
}

type legacyPromptImage struct {
	Blob      string        `json:"blob"`
	ID        int           `json:"id"`
	Path      *string       `json:"path"`
	MediaType *string       `json:"media_type"`
	Snapshot  *string       `json:"snapshot_path"`
	Digest    string        `json:"snapshot_sha256"`
	Inline    *string       `json:"inline_data"`
	SourceRef savedImageRef `json:"source_ref,omitempty"`
}

// A host reference can be the only copy of an embedded attachment. Its display
// path may happen to name a local file that has nothing to do with the image.
func (im legacyPromptImage) hostReference() (model.Image, bool) {
	if im.SourceRef == "" || im.Blob != "" || im.Inline != nil || im.Snapshot != nil || im.Digest != "" ||
		im.Path == nil || im.MediaType == nil || !attachment.SupportedImageType(*im.MediaType) {
		return model.Image{}, false
	}
	return model.Image{ID: im.ID, Name: *im.Path, MediaType: *im.MediaType, SourceRef: string(im.SourceRef)}, true
}

func restoreLegacyImages(dir string, saved []legacyPromptImage) ([]model.Image, error) {
	var images []model.Image
	for _, src := range saved {
		if src.Path == nil || src.MediaType == nil || src.ID < 0 {
			return nil, ErrInvalidSessionFormat
		}
		if ref, ok := src.hostReference(); ok {
			images = append(images, ref)
			continue
		}
		im := model.Image{ID: src.ID, Name: *src.Path, MediaType: *src.MediaType, SourceRef: string(src.SourceRef)}
		if src.Inline == nil && src.Snapshot == nil {
			// The oldest records only named a file. Capture it once on import.
			path, err := filepath.Abs(im.Name)
			if err != nil || im.ID == 0 {
				continue
			}
			loaded, err := attachment.LoadImagePath("", path)
			if err != nil {
				continue
			}
			im.MediaType = loaded.MediaType
			im.Base64, im.Width, im.Height = loaded.Base64, loaded.Width, loaded.Height
		} else {
			var data []byte
			if src.Inline != nil {
				// v1 stores raw bytes in a JSON string. v2 uses base64.
				data = []byte(*src.Inline)
			} else {
				var err error
				data, err = readLegacyImage(dir, *src.Snapshot)
				if err != nil {
					return nil, err
				}
			}
			sum := sha256.Sum256(data)
			if src.Digest == hex.EncodeToString(sum[:]) {
				if loaded, err := attachment.ImageFromBytes(im.Name, data); err == nil && loaded.MediaType == im.MediaType {
					im.Base64, im.Width, im.Height = loaded.Base64, loaded.Width, loaded.Height
				}
			}
		}
		images = append(images, im)
	}
	return images, nil
}

func readLegacyImage(dir, path string) ([]byte, error) {
	leaf, ok := strings.CutPrefix(path, "images/")
	if !ok {
		// An older absolute path may name a profile that has since moved.
		marker := "/" + filepath.Base(dir) + "/images/"
		at := strings.LastIndex(path, marker)
		if at < 0 {
			return nil, nil
		}
		leaf = path[at+len(marker):]
	}
	if !filepath.IsLocal(leaf) || leaf == "." || strings.ContainsAny(leaf, "/\\") {
		return nil, nil
	}
	images := filepath.Join(dir, "images")
	if err := checkStoreDirectory(images); err != nil {
		return nil, err
	}
	f, err := openSnapshotFile(filepath.Join(images, leaf))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	// fx refuses conversion if the stored image exceeds its 64 MiB record
	// limit. Its image reader can send images up to the attachment limit.
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() > 64<<20 {
		return nil, ErrInvalidSessionFormat
	}
	if info.Size() > attachment.MaxImageBytes {
		return nil, nil
	}
	return io.ReadAll(io.LimitReader(f, attachment.MaxImageBytes+1))
}

func (s *Session) importLegacyToolImages(artifacts fxArtifacts, handle string) error {
	name, digest, ok := imageResultFile(handle)
	if !ok || name != handle {
		return ErrInvalidSessionFormat
	}
	path, expected, err := artifacts.locate("tool-results", name, digest)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	data, err := readImageResultFile(path, expected)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, errImageResultDigest) {
		return nil
	}
	if err != nil {
		return err
	}
	dst, err := s.imageDirFor(s.id)
	if err != nil {
		return err
	}
	_, err = saveImageBytesAt(filepath.Join(dst, name), data, sha256.Sum256(data))
	return err
}

// fx v2 can place the bytes directly in the journal or refer to a session blob.
// Imported attachments never depend on the path displayed in the old prompt.
func restoreFXImages(dir string, saved []legacyPromptImage) ([]model.Image, error) {
	var images []model.Image
	for _, src := range saved {
		if src.Path == nil || src.MediaType == nil || src.ID < 0 {
			return nil, ErrInvalidSessionFormat
		}
		var data []byte
		var err error
		if ref, ok := src.hostReference(); ok {
			images = append(images, ref)
			continue
		}
		switch {
		case src.Blob != "":
			if src.Inline != nil || src.Digest != "" || src.Snapshot != nil {
				return nil, ErrInvalidSessionFormat
			}
			data, err = readFXBlob(dir, src.Blob, attachment.MaxImageBytes)
		case src.Inline != nil:
			data, err = base64.StdEncoding.Strict().DecodeString(*src.Inline)
			if int64(len(data)) > attachment.MaxImageBytes {
				return nil, ErrInvalidSessionFormat
			}
			if src.Digest != "" {
				digest := sha256.Sum256(data)
				if hex.EncodeToString(digest[:]) != src.Digest {
					return nil, ErrInvalidSessionFormat
				}
			}
		default:
			return nil, errors.New("gx cannot restore this fx prompt image without its saved bytes")
		}
		if err != nil {
			return nil, err
		}
		im, err := attachment.ImageFromBytes(*src.Path, data)
		if err != nil || im.MediaType != *src.MediaType {
			return nil, ErrInvalidSessionFormat
		}
		im.ID, im.SourceRef = src.ID, string(src.SourceRef)
		images = append(images, im)
	}
	return images, nil
}

func savedLegacyImagePack(profile, id, handle string, original [sha256.Size]byte) bool {
	dir := profile
	for _, part := range []string{"session-files", id, "images"} {
		dir = filepath.Join(dir, part)
		if err := checkStoreDirectory(dir); err != nil {
			return false
		}
	}
	data, err := readImageResult(dir, handle)
	return err == nil && sha256.Sum256(data) == original
}

// Older fx sessions used per-turn ordinals. Claim unique markers across the
// whole conversation before assigning the lowest available IDs to other images.
func repairInlineImageIDs(turns []legacyInlineTurn) {
	type slot struct{ start, end, id int }
	slots := make([][]slot, len(turns))
	count := map[int]int{}
	used := map[int]bool{}
	const prefix = "[Image #"
	for i, turn := range turns {
		for _, im := range turn.User.Images {
			if im.ID > 0 {
				used[im.ID] = true
			}
		}
		if turn.compacted != nil {
			continue
		}
		text := string(*turn.User.Text)
		for offset := 0; offset < len(text); {
			pos := strings.Index(text[offset:], prefix)
			if pos < 0 {
				break
			}
			start := offset + pos
			offset = start + len(prefix)
			id := -1
			if n := strings.IndexByte(text[offset:], ']'); n >= 0 {
				digits := text[offset : offset+n]
				v, err := strconv.ParseUint(digits, 10, strconv.IntSize-1)
				if err == nil {
					id = int(v)
					count[id]++
				}
				offset += n + 1
			}
			if len(slots[i]) < len(turn.User.Images) {
				slots[i] = append(slots[i], slot{start, offset, id})
			}
		}
	}
	for i, turn := range turns {
		for j, s := range slots[i] {
			if turn.User.Images[j].ID == 0 && s.id > 0 && count[s.id] == 1 && !used[s.id] {
				turn.User.Images[j].ID = s.id
				used[s.id] = true
			}
		}
	}
	next := 1
	for i, turn := range turns {
		if turn.compacted != nil {
			continue
		}
		text := string(*turn.User.Text)
		var b strings.Builder
		cursor := 0
		for j := range turn.User.Images {
			if turn.User.Images[j].ID != 0 {
				continue
			}
			for used[next] {
				next++
			}
			id := next
			next++
			turn.User.Images[j].ID = id
			if j < len(slots[i]) {
				s := slots[i][j]
				if s.id >= 0 && s.id != id {
					b.WriteString(text[cursor:s.start])
					b.WriteString(prefix + strconv.Itoa(id) + "]")
					cursor = s.end
				}
			}
		}
		if cursor > 0 {
			b.WriteString(text[cursor:])
			*turn.User.Text = jsonwire.DurableText(b.String())
		}
	}
}
