package provider

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"gx/internal/model"
)

const defaultImageBytes = 30 << 20
const maxRequestImages = 100

var errRequestTooLarge = errors.New("provider rejected request body size")

type imageLimitKey struct{ connection, model string }

func (c *Client) imageLimit(key imageLimitKey) int {
	if v, ok := c.imageLimits.Load(key); ok {
		return v.(int)
	}
	return defaultImageBytes
}

func (c *Client) lowerImageLimit(key imageLimitKey, limit int) int {
	old, loaded := c.imageLimits.LoadOrStore(key, limit)
	for loaded && old.(int) > limit {
		if c.imageLimits.CompareAndSwap(key, old, limit) {
			return limit
		}
		old, loaded = c.imageLimits.Load(key)
	}
	return min(old.(int), limit)
}

// Estimate the minimum cut, reserving room for a recovery note per image.
// A serialized body can exceed the estimate, so the caller measures it again.
func minimumImageCut(sizes []int, bytes int64, limit int) int {
	for i, size := range sizes {
		if len(sizes)-i <= maxRequestImages && bytes <= int64(limit) {
			return i
		}
		bytes = max(0, bytes-int64(size)) + 320
	}
	return len(sizes)
}

// Keep cacheable prompt prefixes stable by cutting at quarter-budget blocks,
// as long as doing so leaves the newest block in the request.
func imageBlockCut(sizes []int, cut, limit int) int {
	if cut == 0 || cut >= len(sizes) {
		return cut
	}
	count := 0
	var bytes int64
	for i, size := range sizes {
		count++
		bytes += int64(size)
		if count < maxRequestImages/4 && bytes < int64(max(1, limit/4)) {
			continue
		}
		end := i + 1
		if end >= len(sizes) {
			return cut
		}
		if end >= cut {
			return end
		}
		count, bytes = 0, 0
	}
	return cut
}

func omitOldestImages(history []model.Message, cut int) []model.Message {
	if cut == 0 {
		return history
	}
	view := slices.Clone(history)
	for i, m := range view {
		n := min(cut, len(m.Images))
		if n == 0 {
			continue
		}
		var notice strings.Builder
		if m.Role == "tool" {
			fmt.Fprintf(&notice, "[%d image(s) from this result not sent to keep the request under the provider's size limit.", n)
			if m.ToolImageHandle != "" {
				fmt.Fprintf(&notice, " Use read_tool_result with handle %s to load them again.", m.ToolImageHandle)
			}
			notice.WriteString("]\n")
		} else {
			for j, im := range m.Images[:n] {
				id := im.ID
				if id == 0 {
					id = j + 1
				}
				fmt.Fprintf(&notice, "[Image #%d not sent to keep the request under the provider's size limit.", id)
				if im.SavedPath != "" {
					fmt.Fprintf(&notice, " Use read_file on %q to see it again.", im.SavedPath)
				}
				notice.WriteString("]\n")
			}
		}
		view[i].Images = m.Images[n:]
		view[i].Content = notice.String() + m.Content
		cut -= n
		if cut == 0 {
			break
		}
	}
	return view
}

func fitImageRequest(ctx context.Context, history []model.Message, limit int, build func([]model.Message) ([]byte, error)) ([]byte, []model.Message, error) {
	var sizes []int
	var total int64
	for _, m := range history {
		for _, im := range m.Images {
			size := len(im.Base64)
			sizes = append(sizes, size)
			total += int64(size)
		}
	}
	cut := minimumImageCut(sizes, total, limit)
	for {
		if err := ctx.Err(); err != nil {
			return nil, nil, err
		}
		view := omitOldestImages(history, cut)
		body, err := build(view)
		if err != nil {
			return nil, nil, err
		}
		extra := minimumImageCut(sizes[cut:], int64(len(body)), limit)
		if extra > 0 {
			cut += extra
			continue
		}
		rounded := imageBlockCut(sizes, cut, limit)
		if rounded > cut {
			if err := ctx.Err(); err != nil {
				return nil, nil, err
			}
			roundView := omitOldestImages(history, rounded)
			smaller, err := build(roundView)
			if err != nil {
				return nil, nil, err
			}
			if len(smaller) <= limit {
				return smaller, roundView, nil
			}
		}
		return body, view, nil
	}
}

func imageCount(history []model.Message) int {
	n := 0
	for _, m := range history {
		n += len(m.Images)
	}
	return n
}
