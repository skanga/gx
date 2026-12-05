package terminal

import (
	"fmt"

	"github.com/charmbracelet/x/term"
)

type turnStatus struct {
	phase         string
	input, output uint64
	painted       string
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
	if t.frame != "" || t.viewerOpen || t.progress.phase == "" {
		return
	}
	w, h, err := term.GetSize(t.fd)
	if err != nil || h < 2 || w < 2 {
		return
	}
	label := "• " + t.progress.phase
	if t.progress.input != 0 || t.progress.output != 0 {
		label += fmt.Sprintf(" (↑%s ↓%s)", compactTokenCount(t.progress.input), compactTokenCount(t.progress.output))
	}
	label = wrapRows(label, w-1)[0]
	if label == t.progress.painted {
		return
	}
	fmt.Fprint(t.Out, "\x1bD\x1b7\r\x1b[2K", label, "\x1b8\x1b[A")
	t.progress.painted = label
}

func (t *Terminal) clearProgressLocked() {
	if t.progress.painted != "" {
		fmt.Fprint(t.Out, "\x1b7\x1b[B\r\x1b[2K\x1b8")
		t.progress.painted = ""
	}
}

func (t *Terminal) resetTurnProgress() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.clearProgressLocked()
	t.progress = turnStatus{}
}
