package terminal

import (
	"fmt"
	"gx/internal/agent"
	"time"
)

type turnClock struct {
	started, paused time.Time
}

func (c *turnClock) wait(waiting bool, now time.Time) {
	if c.started.IsZero() {
		return
	}
	if waiting && c.paused.IsZero() {
		c.paused = now
	} else if !waiting && !c.paused.IsZero() {
		c.started = c.started.Add(max(0, now.Sub(c.paused)))
		c.paused = time.Time{}
	}
}

func (c turnClock) elapsed(now time.Time) time.Duration {
	if !c.paused.IsZero() && c.paused.Before(now) {
		now = c.paused
	}
	return max(0, now.Sub(c.started))
}

type turnStatus struct {
	shellInterruptShown bool
	interruptNotice     string
	clock               turnClock
	compacting          time.Time
	summary             compactionProgress
	stopping            bool
	openPrompts         int
	phase               string
	preview             string
	previewHandle       string
	previewSubject      string
	previewQueries      []string
	input, output       uint64
	painted             string
}

func (t *Terminal) startTurnClock() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.progress.clock.started = time.Now()
	t.progress.phase = "Thinking"
}

func (t *Terminal) updateCompaction(stage agent.CompactionStage, percent int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	now := time.Now()
	p := &t.progress
	switch stage {
	case agent.CompactionStarted:
		p.stopping = false
		p.compacting = now
		p.summary = compactionProgress{}
		p.clock.wait(true, now)
	case agent.CompactionRequested:
		p.summary.asked(now)
	case agent.CompactionWriting:
		p.summary.written(percent, now)
	case agent.CompactionSaving:
		p.summary.saving = true
	case agent.CompactionEnded:
		p.compacting = time.Time{}
		p.stopping = false
		p.clock.wait(p.openPrompts > 0, now)
	}
}

// Paint before signalling cancellation so even a request that stops immediately
// acknowledges the key. A saving checkpoint owns its commit outcome.
func (t *Terminal) showCompactionStopping() bool {
	t.mu.Lock()
	active := !t.progress.compacting.IsZero() && !t.progress.summary.saving
	t.progress.stopping = active
	t.mu.Unlock()
	if active {
		t.paintTurnProgress()
	}
	return active
}

func (t *Terminal) setPromptOpen(open bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if open {
		t.progress.openPrompts++
	} else if t.progress.openPrompts > 0 {
		t.progress.openPrompts--
	}
	t.progress.clock.wait(t.progress.openPrompts > 0 || !t.progress.compacting.IsZero(), time.Now())
}

func (t *Terminal) updateTurnProgress(phase string, input, output uint64) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.progress.phase, t.progress.input, t.progress.output = phase, input, output
}

// The status occupies one temporary row below the output cursor. Save the
// column after indexing down so scrolling at the bottom margin is accounted for.
func (t *Terminal) paintTurnProgress() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.paintTurnProgressLocked()
}

func (t *Terminal) paintTurnProgressLocked() {
	if t.frame != "" || t.viewerOpen || (t.progress.phase == "" && t.progress.compacting.IsZero()) {
		return
	}
	w, h, err := t.size()
	if err != nil || h < 2 || w < 2 {
		return
	}
	now := time.Now()
	t.progress.summary.observe(now)
	label := t.progress.label(now)
	if t.Agent != nil {
		note := t.hiddenActivity("")
		if wait := subagentWaitLabel(note, "↓"); wait != "" {
			label = wait
		}
		label = withActivityNote(label, note, w-1)
	}
	label = wrapRows(label, w-1)[0]
	if label == t.progress.painted {
		return
	}
	if !t.resumeWrites.deferProgress(label) {
		fmt.Fprint(t.Out, progressPaint(label))
	}
	t.progress.painted = label
}

func progressPaint(label string) string {
	return "\x1bD\x1b7\r\x1b[2K" + label + "\x1b8\x1b[A"
}

func (p turnStatus) label(now time.Time) string {
	if !p.compacting.IsZero() {
		elapsed := max(0, now.Sub(p.compacting)).Truncate(time.Second)
		if p.stopping {
			return fmt.Sprintf("• Stopping compaction (%s)", elapsed)
		}
		return fmt.Sprintf("• Compacting %d%% (%s)", p.summary.percent(), elapsed)
	}
	marker := "•"
	label := p.phase
	if p.preview != "" {
		label = p.preview
		marker = "●"
	}
	if !p.clock.started.IsZero() && !now.Before(p.clock.started) {
		elapsed := p.clock.elapsed(now)
		if p.preview == "" && p.clock.paused.IsZero() && elapsed%(time.Second) >= 500*time.Millisecond {
			marker = " "
		}
		label += fmt.Sprintf(" (%s)", elapsed.Truncate(time.Second))
	}
	if p.input != 0 || p.output != 0 {
		label += fmt.Sprintf(" (↑%s ↓%s)", compactTokenCount(p.input), compactTokenCount(p.output))
	}
	return marker + " " + label
}

func (t *Terminal) clearProgressLocked() {
	if t.progress.painted != "" {
		if !t.resumeWrites.deferProgress("") {
			fmt.Fprint(t.Out, "\x1b7\x1b[B\r\x1b[2K\x1b8")
		}
		t.progress.painted = ""
	}
}

func (t *Terminal) resetTurnProgress() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.clearProgressLocked()
	t.progress = turnStatus{}
}
