package permissions

import (
	"context"
	"crypto/sha256"
	"io"

	"gx/internal/model"
	"gx/internal/workspace"
)

const maxReviewHolds = 64
const maxUnavailableReviews = 64

// Turn keeps permission decisions that fx preserves until the next user turn.
type Turn struct {
	// ReviewSkipped reports an automatic review that could not start, before any fallback prompt.
	ReviewSkipped func(context.Context, model.Call, string)
	holds         map[[sha256.Size]byte]HeldReview
	declines      map[[sha256.Size]byte]string
	unavailable   int
}

func reviewIdentity(call model.Call) [sha256.Size]byte {
	h := sha256.New()
	io.WriteString(h, "fx.permission-action.v1\x00")
	io.WriteString(h, call.Name)
	io.WriteString(h, "\x00")
	io.WriteString(h, call.Arguments)
	var key [sha256.Size]byte
	h.Sum(key[:0])
	return key
}

type HeldReview struct {
	Result, Rationale                string
	RationaleBytes, RationaleOmitted int
}

// Preserved runs after action preparation, before consulting grants and rules.
func (t *Turn) Preserved(mode string, a *workspace.Action) HeldReview {
	if len(t.declines) > 0 {
		if key, ok := a.ExternalMutationIdentity(); ok {
			if result := t.declines[key]; result != "" {
				return HeldReview{Result: result}
			}
		}
	}
	if mode == "auto" && len(t.holds) > 0 {
		return t.holds[reviewIdentity(a.Call)]
	}
	return HeldReview{}
}

func (t *Turn) hold(a *workspace.Action, result, rationale string) string {
	if len(t.holds) < maxReviewHolds {
		if t.holds == nil {
			t.holds = make(map[[sha256.Size]byte]HeldReview)
		}
		held := HeldReview{Result: result}
		held.Rationale, held.RationaleBytes, held.RationaleOmitted = model.ReviewTracePayload(rationale, 1024)
		t.holds[reviewIdentity(a.Call)] = held
	}
	return result
}

func (t *Turn) decline(a *workspace.Action) string {
	result := denied(a.Call.Name, "user_denied", "Permission denied by user", "The tool did not run. Do not retry unchanged; explain the denial or use a safer allowed alternative.")
	if key, ok := a.ExternalMutationIdentity(); ok {
		if t.declines == nil {
			t.declines = make(map[[sha256.Size]byte]string)
		}
		t.declines[key] = result
	}
	return result
}

func (t *Turn) unavailableResult(tool string, err error) string {
	if t.unavailable < maxUnavailableReviews {
		t.unavailable++
	}
	return reviewUnavailable(tool, err)
}
