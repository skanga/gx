package session

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"gx/internal/attachment"
	"gx/internal/model"
)

type checkpointCachedImage struct {
	image model.Image
	size  int
}
type checkpointImageResolver struct {
	named        bool
	readImage    func(string) ([]byte, error)
	cache        map[string]checkpointCachedImage
	count, bytes int
}

// Resolve and verify original pixels before adding them to the restored history.
// The default fx journal window bounds the number and total size of images.
func (r *checkpointImageResolver) resolve(name string, size *int, media string) (model.Image, error) {
	var empty model.Image
	digest, err := hex.DecodeString(name)
	if !r.named || err != nil || len(digest) != sha256.Size || hex.EncodeToString(digest) != name || size == nil || *size <= 0 || *size > attachment.MaxImageBytes || !attachment.SupportedImageType(media) {
		return empty, invalidCheckpoint
	}
	r.count++
	if r.count > maxWindowImages || *size > maxWindowBytes-r.bytes {
		return empty, errors.New("checkpoint exceeds the image window")
	}
	r.bytes += *size
	if cached, ok := r.cache[name]; ok {
		im := cached.image
		if im.MediaType != media || cached.size != *size {
			return empty, invalidCheckpoint
		}
		return im, nil
	}
	if r.readImage == nil {
		return empty, fmt.Errorf("checkpoint requires image %s", name)
	}
	raw, err := r.readImage(name)
	if err != nil {
		return empty, fmt.Errorf("read checkpoint image %s: %w", name, err)
	}
	if len(raw) != *size {
		return empty, invalidCheckpoint
	}
	sum := sha256.Sum256(raw)
	if !bytes.Equal(sum[:], digest) {
		return empty, invalidCheckpoint
	}
	img, err := attachment.ImageFromBytes("", raw)
	if err != nil || img.MediaType != media {
		return empty, invalidCheckpoint
	}
	r.cache[name] = checkpointCachedImage{img, *size}
	return img, nil
}
