package session

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"gx/internal/attachment"
	"gx/internal/model"
	"gx/internal/safepath"
)

// RestoredDraft holds accepted input until the terminal or editor claims it.
type RestoredDraft struct {
	Prompts                   []model.Message
	Unreadable, MissingImages int
}

func (s *Session) TakeRestoredDraft() (*RestoredDraft, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	if next.RestoredDraft == nil && len(next.PendingEditorInputs) == 0 {
		return nil, nil
	}
	draft := new(RestoredDraft)
	if next.RestoredDraft != nil {
		*draft = *next.RestoredDraft
		draft.Prompts = slices.Clip(draft.Prompts)
	}
	for _, text := range next.PendingEditorInputs {
		draft.Prompts = append(draft.Prompts, model.Message{Role: "user", Content: text})
	}
	next.RestoredDraft = nil
	next.PendingEditorInputs = nil
	if err := s.saveMetadata(next); err != nil {
		return nil, err
	}
	return draft, nil
}

func restoreFXInputs(dir string, accepted []fxRecord, settled map[uint64]bool) (*RestoredDraft, error) {
	var draft *RestoredDraft
	for _, r := range accepted {
		var id uint64
		if err := json.Unmarshal(r.ID, &id); err != nil {
			return nil, err
		}
		if settled[id] {
			continue
		}
		if draft == nil {
			draft = new(RestoredDraft)
		}
		text := r.Text
		const prefix = `{"$blob":"`
		if len(text) == len(prefix)+64+2 && strings.HasPrefix(text, prefix) && strings.HasSuffix(text, `"}`) {
			hash := text[len(prefix) : len(prefix)+64]
			if slices.Contains(r.Blobs, hash) {
				raw, err := readFXBlob(dir, hash, 512<<20)
				if errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrInvalidSessionFormat) {
					draft.Unreadable++
					continue
				}
				if err != nil {
					return nil, err
				}
				text = string(raw)
			}
		}
		if text == "" || !utf8.ValidString(text) {
			draft.Unreadable++
			continue
		}
		msg := model.Message{Role: "user", Content: text}
		for _, img := range r.Images {
			if restored, ok := restoreFXInputImage(dir, img); ok {
				msg.Images = append(msg.Images, restored)
			} else {
				draft.MissingImages++
			}
		}
		draft.Prompts = append(draft.Prompts, msg)
	}
	return draft, nil
}

func restoreFXInputImage(dir string, img legacyPromptImage) (model.Image, bool) {
	if img.ID <= 0 || img.Snapshot == nil || img.Path == nil || img.MediaType == nil || img.Inline != nil || img.Blob != "" {
		return model.Image{}, false
	}
	path := *img.Snapshot
	if !filepath.IsAbs(path) {
		leaf, ok := strings.CutPrefix(path, "images/")
		if !ok || !filepath.IsLocal(leaf) || leaf == "." || strings.ContainsAny(leaf, "/\\") {
			return model.Image{}, false
		}
		profile := filepath.Dir(filepath.Dir(filepath.Dir(dir)))
		path = filepath.Join(profile, "session-files", filepath.Base(dir), "images", leaf)
	}
	f, err := safepath.OpenSessionFile(path)
	if err != nil {
		return model.Image{}, false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > attachment.MaxImageBytes {
		return model.Image{}, false
	}
	raw, err := io.ReadAll(io.LimitReader(f, attachment.MaxImageBytes+1))
	if err != nil || len(raw) > attachment.MaxImageBytes {
		return model.Image{}, false
	}
	digest := sha256.Sum256(raw)
	if hex.EncodeToString(digest[:]) != img.Digest {
		return model.Image{}, false
	}
	image, err := attachment.ImageFromBytes(*img.Path, raw)
	image.ID = img.ID
	return image, err == nil && image.MediaType == *img.MediaType
}
