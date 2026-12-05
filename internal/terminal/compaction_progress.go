package terminal

import "time"

// Each request earns up to half the remaining progress while waiting for
// notes. Once notes arrive, only their coverage moves the estimate.
type compactionProgress struct {
	floor, base, notes int64
	waited             time.Duration
	seen               time.Time
	waiting, saving    bool
}

func (p *compactionProgress) observe(now time.Time) {
	gap := now.Sub(p.seen)
	if p.waiting && gap > 0 && gap <= time.Minute {
		p.waited = min(p.waited+gap, 24*time.Hour)
	}
	p.seen = now
}

func (p compactionProgress) hundredths() int64 {
	ms := p.waited.Milliseconds()
	share := 5000 * ms / (60000 + ms)
	room, span := 9900-p.floor, 99-p.base
	if span == 0 {
		return p.floor + room*share/10000
	}
	return p.floor + room*(share*span+(10000-share)*(p.notes-p.base))/(10000*span)
}

func (p *compactionProgress) asked(now time.Time) {
	p.observe(now)
	p.floor, p.base = p.hundredths(), p.notes
	p.waited, p.waiting = 0, true
}

func (p *compactionProgress) written(percent int, now time.Time) {
	n := int64(min(99, percent))
	if n <= p.notes {
		return
	}
	p.observe(now)
	p.notes, p.waiting = n, false
}

func (p compactionProgress) percent() int64 {
	if p.saving {
		return 100
	}
	return p.hundredths() / 100
}
