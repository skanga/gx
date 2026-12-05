package provider

import "gx/internal/model"

type streamProgress struct {
	report               model.StreamProgress
	reasoning, arguments model.TokenEstimator
}

func (p *streamProgress) add(e *model.TokenEstimator, text string) {
	if p.report == nil || text == "" {
		return
	}
	before := e.Count()
	e.Add(text)
	if e.Count() != before {
		p.report(p.reasoning.Count(), p.arguments.Count())
	}
}
