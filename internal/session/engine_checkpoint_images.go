package session

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"gx/internal/attachment"
	"gx/internal/model"
)

// CheckpointImageError identifies a named image whose stored bytes cannot
// satisfy the checkpoint. A host read failure is returned separately.
type CheckpointImageError struct {
	Digest   string
	Mismatch bool
}

func (e *CheckpointImageError) Error() string {
	if e.Mismatch {
		return invalidCheckpoint.Error()
	}
	return "checkpoint has no image for digest " + e.Digest
}

type checkpointImageDescriptor struct {
	size  int
	media string
}

type checkpointImageResolver struct {
	named       bool
	readImage   func(string) ([]byte, error)
	descriptors map[string]checkpointImageDescriptor
}

// Record size and type while parsing. A host read is needed only if this
// occurrence stays inside the image window after the whole history is known.
func (r *checkpointImageResolver) describe(name string, size *int, media string) (model.Image, error) {
	if !r.named || !validArtifactDigest(name) || size == nil || *size <= 0 || *size > attachment.MaxImageBytes || !attachment.SupportedImageType(media) {
		return model.Image{}, invalidCheckpoint
	}
	desc := checkpointImageDescriptor{size: *size, media: media}
	if prior, ok := r.descriptors[name]; ok && prior != desc {
		return model.Image{}, invalidCheckpoint
	}
	r.descriptors[name] = desc
	return model.Image{MediaType: media, StoredDigest: name}, nil
}

func (r *checkpointImageResolver) load(history []model.Message) error {
	cache := make(map[string]model.Image)
	var count, total int
	for _, m := range history {
		for i := range m.Images {
			im := &m.Images[i]
			name := im.StoredDigest
			if name == "" {
				continue
			}
			size := r.descriptors[name].size
			count++
			if count > maxWindowImages || size > maxWindowBytes-total {
				return errors.New("checkpoint exceeds the image window")
			}
			total += size
			pixels, ok := cache[name]
			if !ok {
				var err error
				pixels, err = r.read(name, size, im.MediaType)
				if err != nil {
					return err
				}
				cache[name] = pixels
			}
			im.Base64, im.Width, im.Height = pixels.Base64, pixels.Width, pixels.Height
		}
	}
	return nil
}

func (r *checkpointImageResolver) read(name string, size int, media string) (model.Image, error) {
	var empty model.Image
	if r.readImage == nil {
		return empty, &CheckpointImageError{Digest: name}
	}
	raw, err := r.readImage(name)
	if err != nil {
		return empty, fmt.Errorf("read checkpoint image %s: %w", name, err)
	}
	if raw == nil {
		return empty, &CheckpointImageError{Digest: name}
	}
	if len(raw) != size {
		return empty, &CheckpointImageError{Digest: name, Mismatch: true}
	}
	sum := sha256.Sum256(raw)
	if hex.EncodeToString(sum[:]) != name {
		return empty, &CheckpointImageError{Digest: name, Mismatch: true}
	}
	img, err := attachment.ImageFromBytes("", raw)
	if err != nil || img.MediaType != media {
		return empty, invalidCheckpoint
	}
	return img, nil
}
