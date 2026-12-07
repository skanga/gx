package provider

import "gx/internal/model"

type streamProgress struct {
	firstOutput          func()
	report               model.StreamProgress
	reasoning, arguments model.TokenEstimator
}

func (p *streamProgress) started() {
	if p.firstOutput != nil {
		p.firstOutput()
	}
}

func (p *streamProgress) add(e *model.TokenEstimator, text string) {
	if text != "" && e == &p.reasoning {
		p.started()
	}
	if p.report == nil || text == "" {
		return
	}
	before := e.Count()
	e.Add(text)
	if e.Count() != before {
		p.report(p.reasoning.Count(), p.arguments.Count())
	}
}
