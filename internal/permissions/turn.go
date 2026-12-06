package permissions

import (
	"crypto/sha256"
	"io"

	"gx/internal/model"
	"gx/internal/workspace"
)

const maxReviewHolds = 64
const maxUnavailableReviews = 64

// Turn keeps permission decisions that fx preserves until the next user turn.
type Turn struct {
	holds       map[[sha256.Size]byte]string
	declines    map[[sha256.Size]byte]string
	unavailable int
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

// Preserved runs after action preparation, before consulting grants and rules.
func (t *Turn) Preserved(mode string, a *workspace.Action) string {
	if len(t.declines) > 0 {
		if key, ok := a.ExternalMutationIdentity(); ok {
			if result := t.declines[key]; result != "" {
				return result
			}
		}
	}
	if mode == "auto" && len(t.holds) > 0 {
		return t.holds[reviewIdentity(a.Call)]
	}
	return ""
}

func (t *Turn) hold(a *workspace.Action, advice string) string {
	result := reviewHeld(a.Call.Name, advice)
	if len(t.holds) < maxReviewHolds {
		if t.holds == nil {
			t.holds = make(map[[sha256.Size]byte]string)
		}
		t.holds[reviewIdentity(a.Call)] = result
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
