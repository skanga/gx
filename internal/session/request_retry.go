package session

import (
	"slices"
	"time"

	"gx/internal/model"
	"gx/internal/profile"
)

// RequestRetry belongs to the pending model request. A relaunch resends
// immediately while preserving the attempt number and backoff progression.
type RequestRetry struct {
	MalformedCalls int                `json:",omitempty"`
	ToolRecovery   model.ToolRecovery `json:",omitempty"`
	// Malformed feedback replaces the recovery prompt for one send only.
	FeedbackPending     bool `json:",omitempty"`
	RegenerateLocalCall bool `json:",omitempty"`
	UnreadableReplies   int  `json:",omitempty"`
	UnexpectedErrors    int  `json:",omitempty"`
	ServerStreak        int
	FilterResends       int
	AwaitFilterChoice   bool
	RepeatedChildWait   bool   `json:",omitempty"`
	RejectedNotice      string `json:",omitempty"`
	AwaitShorterRequest bool   `json:",omitempty"`
	DailyLimitModel     string `json:",omitempty"`
	OfferGeminiKey      bool   `json:",omitempty"`
	SubscriptionAccount string `json:",omitempty"`
	SignInProvider      string `json:",omitempty"`
	SignInFingerprint   string `json:",omitempty"`
	SignInRetryAt       int64  `json:",omitempty"`
	CreditsNotice       string `json:",omitempty"`
	NoFast              bool
	Attempt             int
	Backoff, Offline    int
	Cause               string
}

func (r RequestRetry) WaitingForChoice() bool {
	return r.CreditsNotice != "" || r.RejectedNotice != "" || r.AwaitShorterRequest || r.AwaitFilterChoice
}

func (r RequestRetry) ParentMayRetry() bool {
	return r.RejectedNotice != "" && !r.RepeatedChildWait
}

// BeginRecoveryWait records the work and the prompt together. A later model
// step can start a fresh retry sequence within the same delegated work.
func (s *Session) BeginRecoveryWait(r *RequestRetry, workID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	saved := *r
	saved.RepeatedChildWait = workID != "" && next.ChildWaitWorkID == workID
	next.ChildWaitWorkID = workID
	next.RequestRetry = &saved
	if err := s.saveMetadata(next); err != nil {
		return err
	}
	*r = saved
	if saved.ParentMayRetry() && len(next.PendingSteering) > 0 && s.cancelRequest != nil {
		s.cancelRequest(ErrSteered)
	}
	return nil
}

// A person's steering changes the pending request. Parent feedback stays
// queued until the retried request has completed.
func (s *Session) ContinueWithQueuedFeedback(r RequestRetry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	if len(next.PendingSteering) == 0 || next.onlyParentFeedback() {
		return nil
	}
	next.RequestRetry = &r
	if err := s.saveMetadata(next); err != nil {
		return err
	}
	return ErrSteered
}

func (s *Session) RequestRetry() RequestRetry {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.RequestRetry != nil {
		return *s.state.RequestRetry
	}
	return RequestRetry{}
}
func (s *Session) SaveRequestRetry(r RequestRetry, automaticResend bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	if automaticResend {
		for i := len(next.Messages) - 1; i >= 0; i-- {
			if next.Messages[i].Role != "user" {
				continue
			}
			calls := next.Messages[i].ModelCalls
			if n := len(calls); n > 0 && calls[n-1].Purpose == "turn" && calls[n-1].Outcome == "failed" {
				calls = slices.Clone(calls)
				calls[n-1].NextTry = r.Attempt
				next.Messages = slices.Clone(next.Messages)
				next.Messages[i].ModelCalls = calls
			}
			break
		}
	}
	next.RequestRetry = &r
	return s.saveMetadata(next)
}

// ContinueChildOnModel saves the picker choice with the pending resend.
// A GPT turn that already recorded its effort must decide its update again
// before the next request can use the newly selected level.
func (s *Session) ContinueChildOnModel(p profile.AgentProfile, retry RequestRetry) error {
	return s.continueOnModel(&p, p.Effort, retry)
}

// ContinueOnModel keeps the root profile intact when retrying on a new model.
func (s *Session) ContinueOnModel(retry RequestRetry) error {
	return s.continueOnModel(nil, s.ReasoningEffort(), retry)
}

func (s *Session) continueOnModel(p *profile.AgentProfile, effort string, retry RequestRetry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	if p != nil {
		next.AgentProfile = p
	}
	retry.CreditsNotice, retry.RejectedNotice = "", ""
	retry.AwaitShorterRequest = false
	retry.DailyLimitModel, retry.OfferGeminiKey = "", false
	retry.SubscriptionAccount = ""
	retry.SignInProvider, retry.SignInFingerprint, retry.SignInRetryAt = "", "", 0
	next.RequestRetry = &retry
	for i := len(next.Messages) - 1; i >= 0; i-- {
		m := next.Messages[i]
		if m.Role != "user" {
			continue
		}
		if m.TurnEffort != "" && m.TurnEffort != effort {
			m.TurnEffort = effort
			m.EffortRevision = 0
			m.EffortUpdate = ""
			next.Messages = slices.Clone(next.Messages)
			next.Messages[i] = m
		}
		break
	}
	return s.saveMetadata(next)
}

// Save the recovery evidence or feedback and the pending retry together.
func (s *Session) SaveRecoveryMessage(r RequestRetry, m model.Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	m = m.Clone()
	m.SentAtMS = time.Now().UnixMilli()
	if m.Gateway != nil {
		m.Gateway.Checkpoints = len(next.Checkpoints)
	}
	next.Messages = append(slices.Clip(next.Messages), m)
	next.RequestRetry = &r
	return s.saveMetadata(next)
}

func (s *Session) RecoveredToolIDs() map[string]bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	var ids map[string]bool
	for i := len(s.state.Messages) - 1; i >= 0; i-- {
		m := s.state.Messages[i]
		if m.Role == "user" {
			break
		}
		if m.Gateway != nil && len(m.Gateway.RecoveredIDs) > 0 {
			if ids == nil {
				ids = make(map[string]bool)
			}
			for _, id := range m.Gateway.RecoveredIDs {
				ids[id] = true
			}
		}
	}
	return ids
}

func (s *Session) ClearDuplicateStepRetry() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.RequestRetry == nil {
		return nil
	}
	next := s.state
	next.RequestRetry = nil
	return s.saveMetadata(next)
}
