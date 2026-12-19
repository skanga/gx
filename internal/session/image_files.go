package session

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gx/internal/attachment"
	"gx/internal/filelock"
	"gx/internal/model"
)

// NoteImageFiles projects stable file locations onto a private request history.
// The session snapshot remains portable, including after moving a profile.
func (s *Session) NoteImageFiles(ctx context.Context, history []model.Message) error {
	var dir string
	for i, m := range history {
		if m.Role == "tool" || len(m.Images) == 0 {
			continue
		}
		if dir == "" {
			var err error
			dir, err = s.imageDir()
			if err != nil || dir == "" {
				return err
			}
		}
		used := make(map[int]bool)
		for _, im := range m.Images {
			used[im.ID] = true
		}
		next := 1
		var notes strings.Builder
		history[i].Images = slices.Clone(m.Images)
		for j, im := range m.Images {
			if err := ctx.Err(); err != nil {
				return err
			}
			// Missing legacy snapshots keep their metadata in the transcript.
			// The provider projects an unavailable image as a text notice.
			if im.Base64 == "" {
				continue
			}
			path, err := saveImageFile(dir, im)
			if err != nil {
				return fmt.Errorf("save image attachment: %w", err)
			}
			id := im.ID
			if id <= 0 {
				for used[next] {
					next++
				}
				id = next
				next++
			}
			history[i].Images[j].ID = id
			history[i].Images[j].SavedPath = path
			quoted, err := json.Marshal(path)
			if err != nil {
				return err
			}
			fmt.Fprintf(&notes, "[Image #%d (%s) is saved at %s.]\n", id, im.MediaType, quoted)
		}
		history[i].Content = notes.String() + m.Content
	}
	return nil
}

func (s *Session) imageDir() (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.memory {
		return "", nil
	}
	if s.lock == nil {
		return "", os.ErrClosed
	}
	return s.imageDirFor(s.id)
}

func (s *Session) imageDirFor(id string) (string, error) {
	dir, err := s.filesDir(id)
	if err != nil {
		return "", err
	}
	return ensureFilesDir(filepath.Join(dir, "images"))
}

func saveImageFile(dir string, img model.Image) (string, error) {
	if len(img.Base64) > base64.StdEncoding.EncodedLen(attachment.MaxImageBytes) {
		return "", errors.New("image exceeds size limit")
	}
	data, err := base64.StdEncoding.DecodeString(img.Base64)
	if err != nil {
		return "", err
	}
	if len(data) > attachment.MaxImageBytes {
		return "", errors.New("image exceeds size limit")
	}
	return saveImageBytes(dir, data)
}

func saveImageBytes(dir string, data []byte) (string, error) {
	hash := sha256.Sum256(data)
	return saveImageBytesAt(filepath.Join(dir, hex.EncodeToString(hash[:])), data, hash)
}

func saveImageBytesAt(path string, data []byte, hash [sha256.Size]byte) (string, error) {
	return saveContentFileAt(path, data, hash, 0600)
}

func saveContentFileAt(path string, data []byte, hash [sha256.Size]byte, mode os.FileMode) (string, error) {
	dir := filepath.Dir(path)
	existing, err := openSnapshotFile(path)
	if err == nil {
		h := sha256.New()
		count, readErr := io.Copy(h, io.LimitReader(existing, int64(len(data))+1))
		if err := errors.Join(readErr, existing.Close()); err != nil {
			return "", err
		}
		if count == int64(len(data)) && bytes.Equal(h.Sum(nil), hash[:]) {
			return path, nil
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	// Repair a changed file by replacing it. In-place writes would expose
	// partial contents to tools already reading the previous version.
	tmp, err := os.CreateTemp(dir, ".image-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.Write(data); err == nil {
		err = tmp.Chmod(mode)
	}
	if err == nil {
		err = tmp.Sync()
	}
	if err = errors.Join(err, tmp.Close()); err != nil {
		return "", err
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		return "", err
	}
	return path, filelock.SyncDir(dir)
}

// AttachmentCatalogFor also assigns IDs to snapshots written before gx stored
// session-wide IDs. History order makes those assignments stable on resume.
func AttachmentCatalogFor(messages []model.Message) []model.Image {
	var images []model.Image
	used := map[int]bool{}
	next := 1
	for _, m := range messages {
		if m.Role != "user" && m.Role != "steering" {
			continue
		}
		for _, im := range m.Images {
			if im.ID <= 0 || used[im.ID] {
				for used[next] {
					next++
				}
				im.ID = next
			}
			used[im.ID] = true
			images = append(images, im)
		}
	}
	return images
}

func (s *Session) AttachmentCatalog() []model.Image {
	s.mu.Lock()
	defer s.mu.Unlock()
	return AttachmentCatalogFor(s.state.Messages)
}

func (s *Session) NumberAttachments(images []model.Image) []model.Image {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.numberAttachments(images)
}

// Include queued prompts and steering so the composer can display the
// same number the next submitted attachment will receive.
func (s *Session) NextAttachmentID() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	used, highest := s.attachmentIDs()
	return nextImageID(used, highest)
}

func (s *Session) attachmentIDs() (map[int]bool, int) {
	used := map[int]bool{}
	highest := 0
	for _, messages := range [][]model.Message{s.state.Messages, s.state.PendingSteering, s.state.PendingPrompts} {
		for _, im := range AttachmentCatalogFor(messages) {
			used[im.ID] = true
			highest = max(highest, im.ID)
		}
	}
	return used, highest
}

func nextImageID(used map[int]bool, highest int) int {
	// A legacy ID can already be the largest representable integer.
	for {
		if highest == math.MaxInt {
			highest = 0
		}
		highest++
		if !used[highest] {
			return highest
		}
	}
}

// Called with the session locked so queued updates reserve distinct IDs.
func (s *Session) numberAttachments(images []model.Image) []model.Image {
	if len(images) == 0 {
		return nil
	}
	used, highest := s.attachmentIDs()
	// Reserve explicit IDs first so an unnumbered file cannot take an
	// inline placeholder belonging to a later image in the same prompt.
	numbered := slices.Clone(images)
	for i, im := range numbered {
		if im.ID <= 0 || used[im.ID] {
			numbered[i].ID = 0
			continue
		}
		used[im.ID] = true
		highest = max(highest, im.ID)
	}
	for i, im := range numbered {
		if im.ID != 0 {
			continue
		}
		highest = nextImageID(used, highest)
		numbered[i].ID = highest
		used[highest] = true
	}
	return numbered
}
