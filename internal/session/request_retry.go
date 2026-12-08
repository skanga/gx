package session

import "slices"

// RequestRetry belongs to the pending model request. A relaunch resends
// immediately while preserving the attempt number and backoff progression.
type RequestRetry struct {
	ServerStreak      int
	FilterResends     int
	AwaitFilterChoice bool
	CreditsNotice     string `json:",omitempty"`
	NoFast            bool
	Attempt           int
	Backoff, Offline  int
	Cause             string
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
