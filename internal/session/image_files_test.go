package session

import (
	"math"
	"testing"

	"gx/internal/model"
)

func TestAttachmentNumbersAcrossResumeAndQueue(t *testing.T) {
	s := &Session{}
	s.state.Messages = []model.Message{{Role: "user", Images: []model.Image{{ID: 1}, {ID: 3}, {ID: 9}}}, {Role: "tool", Images: []model.Image{{ID: 80}}}}
	if got := s.NextAttachmentID(); got != 10 {
		t.Fatalf("next after resume: %d", got)
	}
	s.state.PendingSteering = []model.Message{{Role: "steering", Images: []model.Image{{ID: 10}}}}
	s.state.PendingPrompts = []model.Message{{Role: "user", Images: []model.Image{{ID: 13}}}}
	if got := s.NextAttachmentID(); got != 14 {
		t.Fatalf("next after queue: %d", got)
	}
	input := []model.Image{{}, {ID: 14}, {ID: 9}}
	got := s.NumberAttachments(input)
	if got[0].ID != 15 || got[1].ID != 14 || got[2].ID != 16 || input[0].ID != 0 || input[2].ID != 9 {
		t.Fatalf("numbered %+v, original %+v", got, input)
	}
	s.state.Messages[0].Images = append(s.state.Messages[0].Images, model.Image{ID: math.MaxInt})
	if got := s.NextAttachmentID(); got != 2 {
		t.Fatalf("next after maximum: %d", got)
	}
}
