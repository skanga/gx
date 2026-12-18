package terminal

import (
	"fmt"
	"io"
	"sync/atomic"
)

type renderCounters struct {
	bytes, redraws, resizes atomic.Uint64
}

type renderStats struct {
	ANSIBytes        uint64 `json:"ansi_bytes"`
	FullRedraws      uint64 `json:"full_redraws"`
	DebouncedResizes uint64 `json:"debounced_resizes"`
	// fx reserves these fields in its diagnostics.
	FooterUpdates uint64 `json:"footer_updates"`
	StreamChunks  uint64 `json:"stream_chunks"`
}

func (c *renderCounters) snapshot() renderStats {
	return renderStats{ANSIBytes: c.bytes.Load(), FullRedraws: c.redraws.Load(), DebouncedResizes: c.resizes.Load()}
}

type renderWriter struct {
	out      io.Writer
	counters *renderCounters
}

func (w renderWriter) Write(p []byte) (int, error) {
	n, err := w.out.Write(p)
	w.counters.bytes.Add(uint64(n))
	return n, err
}

func (t *Terminal) renderStatsLine() string {
	s := t.counters.snapshot()
	return fmt.Sprintf("* stats: ansi_bytes=%d, redraws=%d, debounced_resizes=%d, footer_updates=%d, stream_chunks=%d", s.ANSIBytes, s.FullRedraws, s.DebouncedResizes, s.FooterUpdates, s.StreamChunks)
}

func (t *Terminal) showRenderStats() {
	line := t.renderStatsLine()
	layout := func(width int) string {
		if width <= 0 {
			return line + "\n"
		}
		b := blockWriter{width: width, continuation: "  ", indent: 2}
		b.writeWords(line)
		return b.out.String() + "\n"
	}
	width := 0
	if t.raw {
		width, _, _ = t.size()
	}
	t.printWithLayout(layout(width), layout)
}
