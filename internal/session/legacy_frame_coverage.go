package session

import "encoding/json"

// A v1 checkpoint names the last frame it covers, which can be in the
// middle of an earlier turn. Keep only counts for each frame as we replay.
type legacyFramePoint struct {
	turns           int
	steps, steering uint64
}

type legacyFrameCoverage struct {
	points                   []legacyFramePoint
	point                    legacyFramePoint
	pendingCalls             int
	pendingAssistant, signed bool
	lastCut                  int
}

func (c *legacyFrameCoverage) observe(kind string, data json.RawMessage) {
	// Compactions are outside the turn in fx. They have a frame number,
	// but do not contribute a step or consume a pending reply.
	if kind == "context_checkpoint" {
		c.points = append(c.points, c.point)
		return
	}
	if c.pendingAssistant && (kind == "assistant" || kind == "interrupted" || kind == "steering" && c.signed) {
		c.point.steps++
	}
	c.pendingAssistant, c.signed = false, false
	switch kind {
	case "assistant":
		var a struct {
			Text       string
			Standalone bool            `json:"standalone_response"`
			Replay     json.RawMessage `json:"provider_replay"`
		}
		json.Unmarshal(data, &a) // Replay already validated the assistant frame.
		c.signed = len(a.Replay) > 0 && string(a.Replay) != "null"
		if a.Standalone {
			c.point.steps++
		} else {
			c.pendingAssistant = a.Text != "" || c.signed
		}
	case "tool_call":
		c.pendingCalls++
	case "tool_result":
		c.pendingCalls--
		if c.pendingCalls == 0 {
			c.point.steps++
		}
	case "steering":
		c.point.steering++
	case "turn_completed", "interrupted":
		c.point = legacyFramePoint{turns: c.point.turns + 1}
		c.pendingCalls = 0
	}
	p := c.point
	if c.pendingAssistant {
		p.steps++
	} // A cut ending at this exact reply counts it as one step.
	c.points = append(c.points, p)
}

func (c *legacyFrameCoverage) checkpoint(state *snapshot, data json.RawMessage) error {
	var v struct {
		Through *int `json:"covers_through_seq"`
		Summary string
	}
	if json.Unmarshal(data, &v) != nil || v.Through == nil || *v.Through < c.lastCut || *v.Through > len(c.points) || v.Summary == "" {
		return ErrInvalidSessionFormat
	}
	c.lastCut = *v.Through
	var p legacyFramePoint
	if c.lastCut > 0 {
		p = c.points[c.lastCut-1]
	}
	if p.turns > len(state.TurnSeals) {
		return ErrInvalidSessionFormat
	}
	// The converter writes an in-turn checkpoint before the open turn.
	// Only a previously finished turn can be named by keep_from_turn.
	// Without that name, fx replays the first following turn whole.
	if p.turns == len(state.TurnSeals) {
		p.steps, p.steering = 0, 0
	}
	cut := Checkpoint{Notes: v.Summary, Folded: true, FX: &fxCheckpoint{ArchiveAfter: len(state.TurnSeals), Steps: p.steps, Steering: p.steering}}
	if p.turns > 0 {
		cut.End = state.TurnSeals[p.turns-1].End
	}
	if err := cut.restoreFXReplay(); err != nil {
		return err
	}
	state.Checkpoints = append(state.Checkpoints, cut)
	return nil
}
