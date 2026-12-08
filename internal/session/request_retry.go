package session

import (
	"slices"

	"gx/internal/profile"
)

// RequestRetry belongs to the pending model request. A relaunch resends
// immediately while preserving the attempt number and backoff progression.
type RequestRetry struct {
	ServerStreak        int
	FilterResends       int
	AwaitFilterChoice   bool
	RejectedNotice      string `json:",omitempty"`
	AwaitShorterRequest bool   `json:",omitempty"`
	DailyLimitModel     string `json:",omitempty"`
	OfferGeminiKey      bool   `json:",omitempty"`
	CreditsNotice       string `json:",omitempty"`
	NoFast              bool
	Attempt             int
	Backoff, Offline    int
	Cause               string
}

func (r RequestRetry) WaitingForChoice() bool {
	return r.CreditsNotice != "" || r.RejectedNotice != "" || r.AwaitShorterRequest || r.AwaitFilterChoice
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
	if err := s.saveMetadata(next); err != nil {
		return err
	}
	if r.RejectedNotice != "" && len(next.PendingSteering) > 0 && s.cancelRequest != nil {
		s.cancelRequest(ErrSteered)
	}
	return nil
}

// ContinueChildOnModel saves the picker choice with the pending resend.
// A GPT turn that already recorded its effort must decide its update again
// before the next request can use the newly selected level.
func (s *Session) ContinueChildOnModel(p profile.AgentProfile, retry RequestRetry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	next.AgentProfile = &p
	retry.CreditsNotice, retry.RejectedNotice = "", ""
	retry.AwaitShorterRequest = false
	retry.DailyLimitModel, retry.OfferGeminiKey = "", false
	next.RequestRetry = &retry
	for i := len(next.Messages) - 1; i >= 0; i-- {
		m := next.Messages[i]
		if m.Role != "user" {
			continue
		}
		if m.TurnEffort != "" && m.TurnEffort != p.Effort {
			m.TurnEffort = p.Effort
			m.EffortRevision = 0
			m.EffortUpdate = ""
			next.Messages = slices.Clone(next.Messages)
			next.Messages[i] = m
		}
		break
	}
	return s.saveMetadata(next)
}
