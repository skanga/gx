package model

import (
	"fmt"
	"slices"
	"strings"
)

// WithholdDroppedImages describes images that left the session's retention
// window before any model-specific image routing sees the request.
func WithholdDroppedImages(history []Message) []Message {
	var projected []Message
	for i, m := range history {
		dropped := func(im Image) bool { return im.DroppedDigest != "" }
		if !slices.ContainsFunc(m.Images, dropped) {
			continue
		}
		if projected == nil {
			projected = slices.Clone(history)
		}
		kept := make([]Image, 0, len(m.Images))
		var notice strings.Builder
		for _, im := range m.Images {
			if !dropped(im) {
				kept = append(kept, im)
				continue
			}
			if m.Role != "tool" {
				fmt.Fprintf(&notice, "[Image #%d is no longer in this session, which keeps only its newest images.]\n", im.ID)
			}
		}
		if m.Role == "tool" {
			count := len(m.Images) - len(kept)
			if count == 1 {
				notice.WriteString("[1 image from this result is no longer in this session, which keeps only its newest images.]\n")
			} else {
				fmt.Fprintf(&notice, "[%d images from this result are no longer in this session, which keeps only its newest images.]\n", count)
			}
		}
		projected[i].Content = notice.String() + m.Content
		projected[i].Images = kept
	}
	if projected != nil {
		return projected
	}
	return history
}
