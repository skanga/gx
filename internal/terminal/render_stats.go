package terminal

import (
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
