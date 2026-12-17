package terminal

import (
	"time"

	"gx/internal/session"
)

type resumeResult struct {
	next *session.Session
	err  error
}

// Only the input loop may install a session. An unbuffered handoff keeps
// ownership of the writer lock with the worker until the loop accepts it.
type resumeOpen struct {
	owner  *sessionPicker
	result <-chan resumeResult
	cancel chan struct{}
	blink  *time.Ticker
	tick   <-chan time.Time
}

func (o *resumeOpen) start(p *sessionPicker, id string, open func() (*session.Session, error)) {
	if o.owner != nil {
		return
	}
	p.resumeFailure = ""
	p.openingID = id
	p.openingLit = true
	result := make(chan resumeResult)
	cancel := make(chan struct{})
	blink := time.NewTicker(500 * time.Millisecond)
	*o = resumeOpen{owner: p, result: result, cancel: cancel, blink: blink, tick: blink.C}
	go func() {
		next, err := open()
		select {
		case result <- resumeResult{next, err}:
		case <-cancel:
			if next != nil {
				next.Close()
			}
		}
	}()
}

func (o *resumeOpen) stop() {
	if o.owner == nil {
		return
	}
	o.blink.Stop()
	close(o.cancel)
	o.owner.openingID = ""
	*o = resumeOpen{}
}

// A menu can dismiss the owner after the unbuffered handoff. In this
// case the input loop owns the writer lock and must release it itself.
func (o *resumeOpen) accept(p *sessionPicker, result resumeResult) bool {
	active := o.owner != nil && o.owner == p
	o.stop()
	if !active && result.next != nil {
		result.next.Close()
	}
	return active
}
