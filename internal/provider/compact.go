package provider

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"gx/internal/model"
)

// CompactionRetention returns zero below the threshold or with an unknown
// model window. Otherwise it returns the number of recent whole turns to keep.
func (c *Client) CompactionRetention(ctx context.Context, history []model.Message, tools []model.Tool, percent uint64) (int, error) {
	caps, err := c.modelCapabilities(ctx, c.Model)
	if err != nil || caps.ContextWindow == 0 {
		return 0, err
	}
	window := uint64(caps.ContextWindow)
	reserve := uint64(caps.MaxOutputTokens)
	if reserve >= window {
		reserve = min(uint64(32768), window/8)
	}
	estimate := func(messages []model.Message, definitions []model.Tool) (uint64, error) {
		messages = projectToolImages(messages, caps.ImageInput)
		build := func(view []model.Message) ([]byte, error) {
			return json.Marshal(requestBody(c.Protocol == "codex", c.Model, c.endpointHash(), view, definitions))
		}
		body, view, err := fitImageRequest(ctx, messages, c.imageLimit(imageLimitKey{c.ConnectionID(), c.Model}), build)
		if err == nil && imageCount(view) > 0 {
			// Encoded pixels consume transport bytes. Counting their base64 as
			// prompt text would trigger compaction even for a single screenshot.
			textView := slices.Clone(view)
			for i, m := range textView {
				if len(m.Images) == 0 {
					continue
				}
				images := slices.Clone(m.Images)
				for j := range images {
					images[j].Base64 = ""
				}
				textView[i].Images = images
			}
			body, err = build(textView)
		}
		return estimateTokens(body), err
	}
	usable := window - reserve
	threshold := usable * percent / 100
	total, err := estimate(history, tools)
	if err != nil || total < threshold {
		return 0, err
	}
	first := 0
	for first < len(history) && history[first].Role != "user" {
		first++
	}
	fixed, err := estimate(history[:first], tools)
	if err != nil {
		return 0, err
	}
	after := min(threshold/2, usable/5)
	recentBudget := (after - min(fixed, after*3/4)) * 40 / 100
	kept := 0
	for i := len(history) - 1; i >= first && kept < 4; i-- {
		if history[i].Role != "user" {
			continue
		}
		cost, err := estimate(history[i:], nil)
		if err != nil {
			return 0, err
		}
		if kept > 0 && cost > recentBudget {
			break
		}
		kept++
	}
	return kept, nil
}

func estimateTokens(body []byte) uint64 {
	var tokens, span uint64
	for _, b := range body {
		if b == ' ' || b >= '\t' && b <= '\r' {
			tokens += (span + 3) / 4
			span = 0
		} else {
			span++
		}
	}
	tokens += (span + 3) / 4
	return tokens
}

func isContextOverflow(detail string) bool {
	detail = strings.ToLower(detail)
	for _, phrase := range []string{"context_length_exceeded", "exceeds the context window", "exceeded the context window", "maximum context length", "maximum prompt length", "input is too long", "prompt is too long", "too many input tokens"} {
		if strings.Contains(detail, phrase) {
			return true
		}
	}
	return false
}
