package session

// RequestRetry belongs to the pending model request. A relaunch resends
// immediately while preserving the attempt number and backoff progression.
type RequestRetry struct {
	ServerStreak     int
	NoFast           bool
	Attempt          int
	Backoff, Offline int
	Cause            string
}

func (s *Session) RequestRetry() RequestRetry {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.RequestRetry != nil {
		return *s.state.RequestRetry
	}
	return RequestRetry{}
}
func (s *Session) SaveRequestRetry(r RequestRetry) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	next.RequestRetry = &r
	return s.saveMetadata(next)
}
