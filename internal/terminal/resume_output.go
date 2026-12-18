package terminal

import (
	"bytes"
	"fmt"
	"io"
	"strings"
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
	interrupted   string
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
		total := 0
		for len(p) > 0 && w.err == nil {
			part := p[:resumeSliceEnd(p)]
			total += w.write(part)
			p = p[len(part):]
		}
		return total, w.err
	}
	return w.out.Write(p)
}

func (w *resumeOutput) write(p []byte) int {
	if len(p) == 0 || w.err != nil {
		return 0
	}
	n, err := w.out.Write(p)
	if err == nil && n != len(p) {
		err = io.ErrShortWrite
	}
	w.err = err
	return n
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

type resumeFooter struct {
	width, height int
	draft, hint   string
	showActivity  bool
}

// Replace the disposable footer with the committed prompts atomically.
// Queued composer redraws have their own update delimiters. Flatten those
// pairs so an early redraw cannot expose the cleared prompt mid-frame.
func (w *resumeOutput) finishFrame() {
	const begin, end = "\x1b[?2026h", "\x1b[?2026l"
	const budget = 160 * 1024
	size := len(begin) + len(w.erase) + w.history.Len() + w.live.Len() + len(end)
	defer w.finishLocked()
	if w.err != nil || w.partial || w.erase == "" || size > budget || !syncUpdatesEnabled() {
		return
	}
	live := w.live.Bytes()
	if bytes.Count(live, []byte(begin)) != bytes.Count(live, []byte(end)) {
		return
	}
	var frame bytes.Buffer
	frame.Grow(size)
	frame.WriteString(begin)
	frame.WriteString(w.erase)
	frame.Write(w.history.Bytes())
	live = bytes.ReplaceAll(live, []byte(begin), nil)
	frame.Write(bytes.ReplaceAll(live, []byte(end), nil))
	frame.WriteString(end)
	w.write(frame.Bytes())
	w.erase = ""
	w.history.Reset()
	w.live.Reset()
}

func (w *resumeOutput) advance(footer resumeFooter) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timer == nil || w.alternate {
		return
	}
	if w.history.Len() <= resumeSliceBytes || w.err != nil {
		w.finishFrame()
		return
	}
	slice := w.history.Next(resumeSliceEnd(w.history.Bytes()))
	complete := slice[len(slice)-1] == '\n'
	// Present the history and footer in a single terminal update so the
	// frame between them never flashes. Control sequences may span slices
	// within an exceptionally long row.
	var frame bytes.Buffer
	synchronized := !w.partial && complete && syncUpdatesEnabled()
	if synchronized {
		frame.WriteString("\x1b[?2026h")
	}
	frame.WriteString(w.erase)
	w.erase = ""
	frame.Write(slice)
	if complete && footer.width > 1 && footer.height > 0 {
		rows := make([]string, 0, 3)
		if w.interrupted != "" {
			rows = append(rows, w.interrupted)
		}
		row := footer.draft
		if w.prompt != "" {
			row = w.prompt
		}
		if row != "" {
			rows = append(rows, row)
		}
		activity := ""
		if footer.showActivity {
			activity = w.progress
			if shell := w.shell.Load(); shell != nil {
				if line := shell.line(); line != "" {
					activity = "● " + line
				}
			}
		}
		if footer.hint != "" {
			activity = footer.hint
		} else if w.interrupted != "" && w.prompt == "" {
			activity = "Interrupted."
		}
		if activity != "" {
			rows = append(rows, activity)
		}
		rows = rows[max(0, len(rows)-footer.height):]
		for i, row := range rows {
			rows[i] = clipPanelText(row, footer.width-1)
		}
		frame.WriteString(strings.Join(rows, "\r\n"))
		if len(rows) > 1 {
			fmt.Fprintf(&frame, "\r\x1b[%dA", len(rows)-1)
			w.erase = "\r\x1b[J"
		} else if len(rows) == 1 {
			w.erase = "\r\x1b[K"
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

func (w *resumeOutput) interrupt() {
	if w == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timer != nil && w.prompt != "" {
		w.interrupted, w.prompt = w.prompt, ""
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
	w.prompt, w.interrupted = "", ""
	w.partial = false
}

// The settled reset will redraw every transcript entry. Release pending live
// output (including host protocol messages) before replacing the main screen.
func (w *resumeOutput) finishForResize() error {
	if w == nil {
		return nil
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timer != nil {
		w.history.Reset()
		w.finishLocked()
	}
	return w.err
}

func (w *resumeOutput) finish() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.finishLocked()
	return w.err
}
