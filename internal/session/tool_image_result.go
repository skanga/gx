package session

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gx/internal/attachment"
	"gx/internal/model"
)

const imageHandlePrefix = "image-result-"

type storedToolImage struct {
	// Only the local artifact uses HostDigest. It keeps the host image's
	// identity alongside the pixels needed by later model requests.
	HostDigest string        `json:"gx_host_digest,omitempty"`
	Ref        string        `json:"inline_ref,omitempty"`
	Size       *int          `json:"inline_size,omitempty"`
	Dropped    bool          `json:"dropped,omitempty"`
	Type       string        `json:"type"`
	MediaType  string        `json:"mimeType"`
	Data       *string       `json:"data,omitempty"`
	SourceRef  savedImageRef `json:"source_ref,omitempty"`
}

func imageResultNotice(handle string) string {
	return "Saved images: " + handle + ". Use read_tool_result with this handle to load them again.\n"
}

func toolImagePayload(images ...model.Image) ([]byte, error) {
	pack := storedToolImages(images)
	for i, im := range images {
		pack[i].HostDigest = im.StoredDigest
	}
	return json.Marshal(pack)
}

func storedToolImages(images []model.Image) []storedToolImage {
	pack := make([]storedToolImage, 0, len(images))
	for _, im := range images {
		entry := storedToolImage{Type: "image", MediaType: im.MediaType, Data: &im.Base64, SourceRef: savedImageRef(im.SourceRef)}
		if im.DroppedDigest != "" {
			entry.Ref, entry.Dropped = im.DroppedDigest, true
			if im.Base64 == "" {
				entry.Data = nil
			}
		}
		pack = append(pack, entry)
	}
	return pack
}

func (s *Session) storeToolImage(images ...model.Image) (string, error) {
	data, err := toolImagePayload(images...)
	if err != nil {
		return "", err
	}
	return s.storeToolImagePack(data)
}

func (s *Session) storeToolImagePack(data []byte) (string, error) {
	dir, err := s.imageDirFor(s.id)
	if err != nil {
		return "", err
	}
	path, err := saveImageBytes(dir, data)
	if err != nil {
		return "", err
	}
	return imageHandlePrefix + filepath.Base(path) + ".txt", nil
}

// Old image packs keep the call name and a shortened content digest in their
// handle. New packs use the full digest as their filename.
func imageResultFile(handle string) (name, digest string, ok bool) {
	if !strings.HasPrefix(handle, imageHandlePrefix) {
		return "", "", false
	}
	if match := legacyResultName.FindStringSubmatch(strings.TrimPrefix(handle, "image-")); match != nil {
		return handle, match[1], true
	}
	digest, ext := strings.CutSuffix(strings.TrimPrefix(handle, imageHandlePrefix), ".txt")
	if !ext || len(digest) != 64 {
		return "", "", false
	}
	raw, err := hex.DecodeString(digest)
	return digest, digest, err == nil && hex.EncodeToString(raw) == digest
}

var errImageResultDigest = errors.New("image result failed its digest check")

func readImageResult(dir, handle string) ([]byte, error) {
	name, digest, ok := imageResultFile(handle)
	if !ok {
		return nil, errors.New("invalid image result handle")
	}
	return readImageResultFile(filepath.Join(dir, name), digest)
}

func readImageResultFile(path, digest string) ([]byte, error) {
	f, err := openSnapshotFile(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	// Allow the 8 MiB image-data budget plus the pack metadata.
	const limit = 8<<20 + 64<<10
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit || !strings.HasPrefix(fmt.Sprintf("%x", sha256.Sum256(data)), digest) {
		return nil, errImageResultDigest
	}
	return data, nil
}

func (s *Session) loadToolImages(handle string) ([]model.Image, error) {
	dir, err := s.imageDirFor(s.id)
	if err != nil {
		return nil, err
	}
	data, err := readImageResult(dir, handle)
	if err != nil {
		return nil, err
	}
	return decodeToolImages(handle, data)
}

func decodeToolImages(handle string, data []byte) ([]model.Image, error) {
	var stored []storedToolImage
	if err := json.Unmarshal(data, &stored); err != nil {
		return nil, err
	}
	return unpackToolImages(handle, stored, nil)
}

func unpackToolImages(handle string, stored []storedToolImage, resolver *checkpointImageResolver) ([]model.Image, error) {
	if len(stored) == 0 || len(stored) > 8 {
		return nil, errors.New("invalid image result count")
	}
	images := make([]model.Image, 0, len(stored))
	encodedBytes := 0
	for _, im := range stored {
		if im.Dropped {
			if (resolver != nil && !resolver.named) || im.Type != "image" || !validArtifactDigest(im.Ref) || im.Data != nil || im.Size != nil || !attachment.SupportedImageType(im.MediaType) {
				return nil, errors.New("invalid dropped tool image")
			}
			images = append(images, model.Image{MediaType: im.MediaType, SourceRef: string(im.SourceRef), DroppedDigest: im.Ref})
			continue
		}
		if resolver != nil && (im.Ref != "" || im.Size != nil) {
			if im.Type != "image" || im.Data != nil {
				return nil, invalidCheckpoint
			}
			image, err := resolver.describe(im.Ref, im.Size, im.MediaType)
			if err != nil {
				return nil, err
			}
			n := base64.StdEncoding.EncodedLen(*im.Size)
			encodedBytes += n
			if n > 5<<20 || encodedBytes > 8<<20 {
				return nil, invalidCheckpoint
			}
			image.SourceRef = string(im.SourceRef)
			images = append(images, image)
			continue
		}
		var data string
		if im.Data != nil {
			data = *im.Data
		}
		encodedBytes += len(data)
		if im.Ref != "" || im.Size != nil || encodedBytes > 8<<20 || im.Type != "image" || len(data) > 5<<20 {
			return nil, errors.New("invalid stored tool image")
		}
		if data == "" && im.SourceRef != "" && attachment.SupportedImageType(im.MediaType) {
			images = append(images, model.Image{Name: handle, MediaType: im.MediaType, SourceRef: string(im.SourceRef)})
			continue
		}
		raw, err := base64.StdEncoding.DecodeString(data)
		if err != nil || im.MediaType == "" || attachment.MediaType(raw) != im.MediaType {
			return nil, errors.New("invalid stored tool image")
		}
		var stored string
		if resolver == nil && im.HostDigest != "" {
			sum := sha256.Sum256(raw)
			if hex.EncodeToString(sum[:]) != im.HostDigest {
				return nil, errors.New("invalid stored tool image digest")
			}
			stored = im.HostDigest
		}
		w, h := attachment.Dimensions(raw, im.MediaType)
		images = append(images, model.Image{StoredDigest: stored, Name: handle, SourceRef: string(im.SourceRef), MediaType: im.MediaType, Base64: data, Width: w, Height: h})
	}
	return images, nil
}

func (s *Session) materializeToolImages(history []model.Message) {
	loaded := make(map[string][]model.Image)
	for i, m := range history {
		if m.Role != "tool" {
			continue
		}
		if m.ToolImageHandle == "" {
			// A session created before image handles stored the bytes in the message.
			if validID(s.id) && slices.ContainsFunc(m.Images, func(im model.Image) bool { return im.DroppedDigest == "" }) {
				if h, err := s.storeToolImage(m.Images...); err == nil {
					history[i].Content = imageResultNotice(h) + m.Content
				}
			}
			continue
		}
		images, ok := loaded[m.ToolImageHandle]
		if !ok {
			var err error
			images, err = s.loadToolImages(m.ToolImageHandle)
			if err != nil {
				history[i].Content = "[Stored tool image unavailable: " + m.ToolImageHandle + ".]\n" + m.Content
				continue
			}
			loaded[m.ToolImageHandle] = images
		}
		history[i].Images = images
	}
}

func (s *Session) RecallToolImages(handle string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, m := range s.state.Messages {
		if m.Role != "tool" {
			continue
		}
		if m.ToolImageHandle == "" && validID(s.id) && len(m.Images) > 0 {
			data, err := toolImagePayload(m.Images...)
			if err == nil && fmt.Sprintf("image-result-%x.txt", sha256.Sum256(data)) == handle {
				_, err = s.storeToolImage(m.Images...)
				return err
			}
		}
		if m.ToolImageHandle == handle && handle != "" {
			_, err := s.loadToolImages(handle)
			return err
		}
	}
	return errors.New("ResultHandleNotFound: copy an image handle from this conversation")
}

func (s *Session) FinishImageRecall(id, text, handle string) error {
	return s.finish(id, "completed", text, nil, false, nil, handle, nil, "", "")
}

func (s *Session) copyToolImages(sourceRoot, source string, messages []model.Message) (bool, error) {
	complete := true
	seen := map[string]bool{}
	for _, m := range messages {
		h := m.ToolImageHandle
		if h == "" || seen[h] {
			continue
		}
		seen[h] = true
		dir, err := sessionSubdir(sourceRoot, source, "images", false)
		if errors.Is(err, os.ErrNotExist) {
			complete = false
			continue
		}
		if err != nil {
			return false, err
		}
		data, err := readImageResult(dir, h)
		if err != nil {
			complete = false
			continue
		}
		dst, err := s.imageDirFor(s.id)
		if err != nil {
			return false, err
		}
		name, _, _ := imageResultFile(h) // readImageResult validated this handle.
		if _, err = saveImageBytesAt(filepath.Join(dst, name), data, sha256.Sum256(data)); err != nil {
			return false, err
		}
	}
	return complete, nil
}
