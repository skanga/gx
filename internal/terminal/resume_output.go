package terminal

import (
	"bytes"
	"io"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

// The event loop writes one slice of history per tick. Live output follows
// history in the normal terminal stream. Between slices a disposable row
// shows the current prompt without committing it to scrollback.
type resumeOutput struct {
	out           io.Writer
	mu            sync.Mutex
	capturing     bool
	history, live bytes.Buffer
	timer         *time.Ticker
	erase         string
	progress      string
	shell         atomic.Pointer[resumeShellOutput]
	partial       bool
	alternate     bool
	prompt        string
	err           error
}

const (
	resumeSliceBytes    = 32 * 1024
	resumeFrameInterval = time.Second / 60
)

func (w *resumeOutput) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.err != nil {
		return 0, w.err
	}
	if w.capturing {
		return w.history.Write(p)
	}
	if w.timer != nil && !w.alternate {
		if w.live.Len()+len(p) <= 256*1024 {
			return w.live.Write(p)
		}
		// A fast stream must not build an unbounded queue behind slow history.
		w.finishLocked()
	}
	if w.err != nil {
		return 0, w.err
	}
	return w.out.Write(p)
}

func (w *resumeOutput) write(p []byte) {
	if len(p) == 0 || w.err != nil {
		return
	}
	n, err := w.out.Write(p)
	if err == nil && n != len(p) {
		err = io.ErrShortWrite
	}
	w.err = err
}

func (w *resumeOutput) begin() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.finishLocked()
	w.capturing = true
}

func (w *resumeOutput) end() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.capturing = false
	if w.history.Len() <= resumeSliceBytes {
		w.finishLocked()
		return
	}
	w.shell.Store(&resumeShellOutput{})
	w.timer = time.NewTicker(resumeFrameInterval)
}

func (w *resumeOutput) tick() <-chan time.Time {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timer == nil || w.alternate {
		return nil
	}
	return w.timer.C
}

func (w *resumeOutput) erasePreview() {
	if w.erase != "" {
		w.write([]byte(w.erase))
		w.erase = ""
	}
}

func (w *resumeOutput) advance(draft string, width int, showActivity bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timer == nil || w.alternate {
		return
	}
	if w.history.Len() <= resumeSliceBytes || w.err != nil {
		w.finishLocked()
		return
	}
	slice := w.history.Next(resumeSliceEnd(w.history.Bytes()))
	complete := slice[len(slice)-1] == '\n'
	// Present the history and footer in a single terminal update so the
	// frame between them never flashes. Control sequences may span slices
	// within an exceptionally long row.
	var frame bytes.Buffer
	synchronized := !w.partial && complete
	if synchronized {
		frame.WriteString("\x1b[?2026h")
	}
	frame.WriteString(w.erase)
	w.erase = ""
	frame.Write(slice)
	row := ""
	if complete && width > 1 {
		if w.prompt != "" {
			draft = w.prompt
		}
		row = clipPanelText(draft, width-1)
		frame.WriteString(row)
		if row != "" {
			w.erase = "\r\x1b[K"
		}
		activity := w.progress
		if shell := w.shell.Load(); showActivity && shell != nil {
			if line := shell.line(); line != "" {
				activity = "● " + line
			}
		}
		if showActivity && activity != "" {
			frame.WriteString("\r\n" + clipPanelText(activity, width-1) + "\r\x1b[A")
			w.erase = "\r\x1b[J"
		}
	}
	if synchronized {
		frame.WriteString("\x1b[?2026l")
	}
	w.write(frame.Bytes())
	w.partial = !complete
	// A slow write may span several ticks. Give input a fresh interval
	// before starting the next slice.
	w.timer.Reset(resumeFrameInterval)
}

// Prefer whole terminal rows. A single large row still needs bounded,
// UTF-8-aligned writes, including on shutdown and when flushing live output.
func resumeSliceEnd(p []byte) int {
	if len(p) <= resumeSliceBytes {
		return len(p)
	}
	if nl := bytes.LastIndexByte(p[:resumeSliceBytes], '\n'); nl >= 0 {
		return nl + 1
	}
	n := resumeSliceBytes
	for n > resumeSliceBytes-utf8.UTFMax+1 && !utf8.RuneStart(p[n]) {
		n--
	}
	return n
}

func (w *resumeOutput) alternateScreen(open bool) {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.alternate == open {
		return
	}
	w.erasePreview()
	if w.timer != nil {
		if open {
			w.timer.Stop()
		} else {
			w.timer.Reset(resumeFrameInterval)
		}
	}
	w.alternate = open
}

func (w *resumeOutput) submitted(prompt string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timer != nil {
		w.prompt = statusLine(prompt, 180)
	}
}

// Temporary progress paints replace one another. Keep only the current
// label while scrollback is filling, including when a tool clears its row.
func (w *resumeOutput) deferProgress(label string) bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timer == nil || w.alternate {
		return false
	}
	w.progress = label
	return true
}

func (w *resumeOutput) finishLocked() {
	w.erasePreview()
	for _, buf := range []*bytes.Buffer{&w.history, &w.live} {
		for buf.Len() > 0 {
			w.write(buf.Next(resumeSliceEnd(buf.Bytes())))
		}
		*buf = bytes.Buffer{}
	}
	if w.timer != nil {
		w.timer.Stop()
		w.timer = nil
	}
	if w.progress != "" {
		w.write([]byte(progressPaint(w.progress)))
		w.progress = ""
	}
	if shell := w.shell.Swap(nil); shell != nil {
		shell.Close()
	}
	w.prompt = ""
	w.partial = false
}

func (w *resumeOutput) finish() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.finishLocked()
	return w.err
}
