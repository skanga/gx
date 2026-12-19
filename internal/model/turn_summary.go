package model

// InterruptionDetails retains the summary fx saved even when it omitted execution steps.
type InterruptionDetails struct {
	TerminalReason string
	CompletedTools []string
	EmptyReply     bool
}

// TurnSummary is stored with the last message of a settled turn.
type TurnSummary struct {
	Failed             bool   `json:",omitempty"`
	CancellationOrigin string `json:",omitempty"`
	// fx v2 uses the origin when resuming but omits it from session detail.
	FXJournalOrigin bool `json:",omitempty"`
	CompletedMS     int64
	DurationMS      int64
	Input, Output   uint64
}

// TokenEstimator counts four-byte groups within ASCII-whitespace-delimited
// spans. Keeping the last span open makes provider chunk boundaries irrelevant.
type TokenEstimator struct {
	tokens uint64
	span   uint64
}

func (e *TokenEstimator) Add(s string) {
	addTokenBytes(e, s)
}

func addTokenBytes[T ~string | ~[]byte](e *TokenEstimator, s T) {
	for i := 0; i < len(s); i++ {
		b := s[i]
		if b == ' ' || b >= '\t' && b <= '\r' {
			e.span = 0
			continue
		}
		if e.span%4 == 0 {
			e.tokens++
		}
		e.span++
	}
}

func (e TokenEstimator) Count() uint64 { return e.tokens }

func TextTokens[T ~string | ~[]byte](s T) uint64 {
	var e TokenEstimator
	addTokenBytes(&e, s)
	return e.Count()
}
