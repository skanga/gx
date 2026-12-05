package model

// CallRecord describes one settled provider request. It belongs to session
// history and is never included in an outbound model request.
type CallRecord struct {
	AtMS          int64            `json:"at_ms"`
	ElapsedMS     int64            `json:"elapsed_ms"`
	Purpose       string           `json:"purpose"`
	Outcome       string           `json:"outcome"`
	Provider      string           `json:"provider"`
	Model         string           `json:"model"`
	ServedModel   string           `json:"served_model,omitempty"`
	GenerationID  string           `json:"generation_id,omitempty"`
	Finish        string           `json:"finish,omitempty"`
	Failure       string           `json:"failure,omitempty"`
	RetryAfter    int64            `json:"retry_after_s,omitempty"`
	NextTry       int              `json:"next_try,omitempty"`
	ResentAs      int              `json:"resent_as_try,omitempty"`
	RecoveredOn   int              `json:"recovered_on_try,omitempty"`
	ShowedText    bool             `json:"showed_text"`
	Input         *int64           `json:"input_tokens,omitempty"`
	Output        *int64           `json:"output_tokens,omitempty"`
	AfterSteps    int              `json:"after_tool_step_count"`
	AfterSteering int              `json:"after_steering_count"`
	Estimate      *RequestEstimate `json:"request_estimate,omitempty"`
}

func (r CallRecord) Clone() CallRecord {
	if r.Input != nil {
		v := *r.Input
		r.Input = &v
	}
	if r.Output != nil {
		v := *r.Output
		r.Output = &v
	}
	if r.Estimate != nil {
		v := *r.Estimate
		r.Estimate = &v
	}
	return r
}
