package session

import (
	"context"
	"errors"
	"slices"
	"time"

	"gx/internal/model"
)

var ErrSteered = errors.New("new user steering")

// QueueSteering stores the input before interrupting an in-flight model request.
// An executing tool keeps the turn's parent context and can finish normally.
func (s *Session) QueueSteering(text string, images []model.Image, skills string, spans ...model.SkillSpan) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.state.TurnRunning || s.state.SuspendedSystem == nil {
		return errors.New("no running turn")
	}
	next := s.state
	next.PendingSteering = append(slices.Clip(next.PendingSteering), model.Message{Role: "steering", SentAtMS: time.Now().UnixMilli(), Content: text, Images: s.numberAttachments(images), SkillContext: skills, SkillSpans: spans})
	if err := s.save(next); err != nil {
		return err
	}
	if s.steeringQueued != nil {
		close(s.steeringQueued)
		s.steeringQueued = nil
	}
	if s.cancelRequest != nil {
		s.cancelRequest(ErrSteered)
	}
	return nil
}

// HasQueuedChildMail covers repeated waits in a single model tool batch.
func (s *Session) HasQueuedChildMail() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(s.state.PendingSteering, func(m model.Message) bool { return m.ChildMail })
}

// WatchSteering reports queued input or signals when new input arrives.
func (s *Session) WatchSteering() (bool, <-chan struct{}) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.state.PendingSteering) > 0 {
		return true, nil
	}
	if s.steeringQueued == nil {
		s.steeringQueued = make(chan struct{})
	}
	return false, s.steeringQueued
}

// StartRequest delivers any pending steering after the preceding tool batch.
// The same snapshot both adds the messages and removes them from the queue.
func (s *Session) StartRequest(parent context.Context, partial string) (context.Context, context.CancelFunc, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := parent.Err(); err != nil {
		return nil, nil, err
	}
	next := s.state
	if len(next.PendingSteering) > 0 {
		next.RequestRetry = nil
		next.Messages = slices.Clone(next.Messages)
		if partial != "" {
			next.Messages[len(next.Messages)-1].InterruptedReply = partial
		}
		next.Messages = append(next.Messages, next.PendingSteering...)
		next.PendingSteering = nil
		if err := s.save(next); err != nil {
			return nil, nil, err
		}
	}
	ctx, cancel := context.WithCancelCause(parent)
	s.cancelRequest = cancel
	return ctx, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		cancel(nil)
		s.cancelRequest = nil
	}, nil
}

// RetractSteering takes the newest still-waiting input back into the composer.
func (s *Session) RetractSteering() (*model.Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	n := len(next.PendingSteering)
	if n == 0 || s.cancelRequest != nil {
		return nil, nil
	}
	draft := next.PendingSteering[n-1].Clone()
	next.PendingSteering = next.PendingSteering[:n-1]
	if err := s.save(next); err != nil {
		return nil, err
	}
	return &draft, nil
}
