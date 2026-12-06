package session

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"gx/internal/attachment"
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
	ID        int           `json:"id"`
	Path      *string       `json:"path"`
	MediaType *string       `json:"media_type"`
	Snapshot  *string       `json:"snapshot_path"`
	Digest    string        `json:"snapshot_sha256"`
	Inline    *string       `json:"inline_data"`
	SourceRef savedImageRef `json:"source_ref"`
}

func restoreLegacyImages(dir string, saved []legacyPromptImage) ([]model.Image, error) {
	var images []model.Image
	for _, src := range saved {
		if src.Path == nil || src.MediaType == nil || src.ID < 0 {
			return nil, ErrInvalidSessionFormat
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

func (s *Session) importLegacyToolImages(dir, handle string) error {
	name, _, ok := imageResultFile(handle)
	if !ok || name != handle {
		return ErrInvalidSessionFormat
	}
	source := filepath.Join(dir, "tool-results")
	if err := checkStoreDirectory(source); err != nil {
		return err
	}
	data, err := readImageResult(source, handle)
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
