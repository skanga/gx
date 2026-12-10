package provider

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"math"
	"math/bits"
	"slices"
	"strings"

	"gx/internal/model"
)

// SummaryModels chooses the session model first. Gateway credentials can also
// submit the same excerpt to a different model family.
func (c *Client) SummaryModels() (primary, fallback string) {
	if c.Protocol != "gateway" || c.TurnModel() == "" {
		return "", ""
	}
	alternate := "zai/glm-5.3"
	if strings.HasPrefix(strings.ToLower(c.TurnModel()), "zai/") {
		alternate = "deepseek/deepseek-v4.1-flash"
	}
	if c.passCoversPair(c.TurnModel(), alternate) {
		return c.TurnModel(), alternate
	}
	if strings.HasPrefix(c.TurnModel(), "anthropic/") {
		return c.TurnModel(), "openai/gpt-6-sol"
	}
	return c.TurnModel(), "anthropic/claude-sonnet-5"
}

func (c *Client) SummaryTurn(ctx context.Context, name string, history []model.Message, emit func(string)) (model.Message, error) {
	caps, err := c.modelCapabilities(ctx, name)
	if err != nil {
		return model.Message{}, err
	}
	effort := ""
	if slices.Contains(caps.Efforts, "none") {
		effort = "none"
	} else if len(caps.Efforts) > 0 {
		effort = caps.Efforts[0]
	}
	return c.turn(ctx, history, nil, emit, name, effort, false, false, nil)
}

type gatewayCompactionKey struct{}

// CompactPrefix submits the conversation prefix and its original tool definitions
// to the current model. Its returned replay belongs to that model.
func (c *Client) CompactPrefix(ctx context.Context, history []model.Message, tools []model.Tool, anchor string) (model.Message, error) {
	vendor := model.GatewayCompactionVendor(c.requestModelID(ctx))
	if c.Protocol != "gateway" || vendor == "" {
		return model.Message{}, errors.New("provider compaction unavailable for this model")
	}
	effort := anchor
	selection := c.TurnSelection(ctx)
	if effort == "" {
		effort = selection.Effort
	}
	ctx = context.WithValue(ctx, gatewayCompactionKey{}, vendor)
	return c.turnRequest(ctx, history, tools, nil, c.requestModelID(ctx), effort, selection.Fast, false, nil, checkpointRequest, false)
}

func gatewayCompactionBlock(parts []json.RawMessage, vendor string) bool {
	if len(parts) != 1 || len(parts[0])+2 > 4<<20 {
		return false
	}
	var p gatewayObject
	if json.Unmarshal(parts[0], &p) != nil {
		return false
	}
	meta := p.object("providerOptions").object(vendor)
	switch vendor {
	case "openai":
		return p.str("type") == "custom" && p.str("kind") == "openai.compaction" && meta.str("itemId") != ""
	case "anthropic":
		return p.str("type") == "text" && meta.str("type") == "compaction" && meta.str("signature") != ""
	}
	return false
}

func usableInputTokens(caps Capabilities) uint64 {
	window := uint64(caps.ContextWindow)
	reserve := uint64(caps.MaxOutputTokens)
	if reserve >= window {
		reserve = min(uint64(32768), window/8)
	}
	return window - reserve
}

// CompactionRetention returns zero below the threshold or with an unknown
// model window. Otherwise it returns the number of recent whole turns to keep.
func (c *Client) CompactionRetention(ctx context.Context, history []model.Message, tools []model.Tool, percent uint64) (int, error) {
	caps, err := c.modelCapabilities(ctx, c.requestModelID(ctx))
	if err != nil || caps.ContextWindow == 0 {
		return 0, err
	}
	connection := c.ConnectionID()
	var baseline model.RequestEstimate
	var exact uint64
	for i := len(history) - 1; i >= 0; i-- {
		m := history[i]
		last := m.RequestEstimate
		if m.Role != "assistant" || last == nil || last.Connection != connection || last.Model != c.requestModelID(ctx) {
			continue
		}
		if m.Usage != nil && m.Usage.Input != nil && *m.Usage.Input > 0 {
			baseline, exact = *last, uint64(*m.Usage.Input)
			break
		}
	}
	effort := c.TurnSelection(ctx).Effort
	estimate := func(messages []model.Message, definitions []model.Tool, calibrate bool) (uint64, error) {
		messages = model.WithholdDroppedImages(messages)
		messages = c.projectVisionReferences(c.requestModelID(ctx), messages)
		messages = projectEarlierImages(messages, currentPromptIndex(messages), caps.ImageInput)
		messages = projectToolImageRoute(messages, caps.ImageInput, c.textOnlyModel(c.requestModelID(ctx)))
		messages = projectRequestImages(messages)
		build := func(view []model.Message) ([]byte, error) {
			body, err := c.buildRequest(c.requestModelID(ctx), c.endpointHash(), effort, view, definitions, caps.Efforts)
			if err != nil {
				return nil, err
			}
			return json.Marshal(body)
		}
		body, view, err := fitImageRequest(ctx, messages, c.imageLimit(imageLimitKey{connection, c.requestModelID(ctx)}), build)
		if err != nil {
			return 0, err
		}
		cost, err := measureRequest(body, view, build)
		if calibrate && err == nil {
			return calibratedTokens(cost, baseline, exact), nil
		}
		return cost.TextTokens, err
	}
	usable := usableInputTokens(caps)
	threshold := usable * percent / 100
	total, err := estimate(history, tools, true)
	if err != nil || total < threshold {
		return 0, err
	}
	first := 0
	for first < len(history) && history[first].Role != "user" {
		first++
	}
	fixed, err := estimate(history[:first], tools, true)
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
		cost, err := estimate(history[i:], nil, false)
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

// Measure the fitted request. Pixel data contributes to transport size and
// identity, while only the surrounding envelope contributes to text cost.
func measureRequest(body []byte, view []model.Message, build func([]model.Message) ([]byte, error)) (model.RequestEstimate, error) {
	cost := model.RequestEstimate{Bytes: uint64(len(body))}
	if imageCount(view) > 0 {
		h := sha256.New()
		writePart := func(s string) {
			var size [8]byte
			binary.BigEndian.PutUint64(size[:], uint64(len(s)))
			h.Write(size[:])
			io.WriteString(h, s)
		}
		textView := slices.Clone(view)
		for i, m := range view {
			if len(m.Images) == 0 {
				continue
			}
			images := slices.Clone(m.Images)
			for j, im := range images {
				writePart(m.Role)
				writePart(im.MediaType)
				writePart(im.Base64)
				images[j].Base64 = ""
			}
			textView[i].Images = images
		}
		cost.ImageDigest = hex.EncodeToString(h.Sum(nil))
		var err error
		body, err = build(textView)
		if err != nil {
			return cost, err
		}
	}
	cost.TextTokens = estimateTokens(body)
	return cost, nil
}

func calibratedTokens(cost, last model.RequestEstimate, exact uint64) uint64 {
	if last.Bytes == 0 || exact == 0 || cost.ImageDigest != last.ImageDigest {
		return cost.TextTokens
	}
	if cost.ImageDigest != "" {
		// Carry forward only the observed cost above the prior text estimate.
		extra := exact - min(exact, last.TextTokens)
		return cost.TextTokens + min(extra, math.MaxUint64-cost.TextTokens)
	}
	hi, lo := bits.Mul64(cost.Bytes, exact)
	if hi >= last.Bytes {
		return math.MaxUint64
	}
	q, r := bits.Div64(hi, lo, last.Bytes)
	if r != 0 && q < math.MaxUint64 {
		q++
	}
	return max(1, q)
}

func estimateTokens(body []byte) uint64 {
	return model.TextTokens(body)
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
