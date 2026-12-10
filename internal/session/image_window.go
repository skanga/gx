package session

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"io"
	"slices"
	"strings"

	"gx/internal/model"
)

// ImageWindow limits the completed history of an engine with a host image store.
type ImageWindow struct {
	Images int
	Bytes  int
}

const maxWindowImages = 4096
const maxWindowBytes = 512 << 20

func DefaultImageWindow() ImageWindow {
	return ImageWindow{Images: maxWindowImages, Bytes: maxWindowBytes}
}

func (s *Session) SetImageWindow(window ImageWindow) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.imageWindow = window
}

// apply updates a private history slice and returns changed message indexes
// in ascending order. Open turns stay outside the retention calculation.
func (w ImageWindow) apply(history []model.Message, open bool) []int {
	return w.applyWithDescriptors(history, open, nil)
}

func (w ImageWindow) applyWithDescriptors(history []model.Message, open bool, descriptors map[string]checkpointImageDescriptor) []int {
	if w.Images == 0 || w.Bytes == 0 {
		return nil
	}
	end := len(history)
	if open {
		marked := slices.ContainsFunc(history, func(m model.Message) bool { return m.OpensPromptTurn })
		for end > 0 {
			end--
			if history[end].OpensPromptTurn || history[end].Role == "user" && !marked {
				break
			}
		}
	}
	var changed []int
	count, remaining := w.Images, w.Bytes
	outside := false
	for i := end - 1; i >= 0; i-- {
		var images []model.Image
		for j := len(history[i].Images) - 1; j >= 0; j-- {
			im := history[i].Images[j]
			if im.DroppedDigest != "" {
				outside = true
				continue
			}
			n := descriptors[im.StoredDigest].size
			if im.Base64 != "" {
				n = base64.StdEncoding.DecodedLen(len(im.Base64)) - (len(im.Base64) - len(strings.TrimRight(im.Base64, "=")))
			}
			if n == 0 {
				continue
			}
			if !outside && count > 0 && n <= remaining {
				count--
				remaining -= n
				continue
			}
			outside = true
			digest := im.StoredDigest
			if digest == "" {
				hash := sha256.New()
				if _, err := io.Copy(hash, base64.NewDecoder(base64.StdEncoding, strings.NewReader(im.Base64))); err != nil {
					continue
				}
				digest = hex.EncodeToString(hash.Sum(nil))
			}
			if images == nil {
				images = slices.Clone(history[i].Images)
			}
			images[j].Base64 = ""
			images[j].StoredDigest = ""
			images[j].DroppedDigest = digest
		}
		if images != nil {
			history[i].Images = images
			changed = append(changed, i)
		}
	}
	slices.Reverse(changed)
	return changed
}

func (s *Session) windowHistory(messages []model.Message, window ImageWindow) ([]model.Message, []int, error) {
	history := slices.Clone(messages)
	for i, m := range history {
		if m.ToolImageHandle == "" {
			continue
		}
		images, err := s.loadToolImages(m.ToolImageHandle)
		if err != nil {
			return nil, nil, err
		}
		history[i].Images = images
	}
	return history, window.apply(history, false), nil
}

// Enforce the window when a turn commits so widening it on reopen cannot
// bring back an evicted image. Keep the original fork times and child lists
// when updating the seals of affected turns.
func (s *Session) commitImageWindow(next *snapshot) error {
	history, changed, err := s.windowHistory(next.Messages, s.imageWindow)
	if err != nil || len(changed) == 0 {
		return err
	}
	next.Messages = slices.Clone(next.Messages)
	for _, i := range changed {
		m := history[i]
		if handle := m.ToolImageHandle; handle != "" {
			newHandle, err := s.storeToolImage(m.Images...)
			if err != nil {
				return err
			}
			m.ToolImageHandle = newHandle
			m.Content = imageResultNotice(newHandle) + strings.TrimPrefix(m.Content, imageResultNotice(handle))
			m.Images = nil
		}
		next.Messages[i] = m
	}
	start := 0
	next.TurnSeals = slices.Clone(next.TurnSeals)
	ops := next.operationIndex()
	for i, seal := range next.TurnSeals {
		pos, _ := slices.BinarySearch(changed, start)
		if pos < len(changed) && changed[pos] < seal.End {
			next.TurnSeals[i].Digest = next.turnDigest(start, seal, ops)
		}
		start = seal.End
	}
	return nil
}
