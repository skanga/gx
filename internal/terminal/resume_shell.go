package terminal

import (
	"bytes"
	"sync"

	"gx/internal/workspace"
)

type resumeShellPipe struct {
	callID string
	stderr bool
}

// Keep a bounded tail per pipe so partial lines and UTF-8 characters survive
// split writes. Shell jobs never wait for the terminal to paint a frame.
type resumeShellOutput struct {
	mu     sync.Mutex
	tails  map[resumeShellPipe][]byte
	latest resumeShellPipe
}

func (w *resumeOutput) newShellOutput() workspace.ShellOutputObserver {
	// Starting a provider request must not wait on a blocked PTY write.
	// A nil slot means replay ended. Each turn owns its own observer so
	// output from a detached command cannot replace the next turn's row.
	active := w.shell.Load()
	if active == nil {
		return nil
	}
	next := &resumeShellOutput{tails: make(map[resumeShellPipe][]byte)}
	if !w.shell.CompareAndSwap(active, next) {
		return nil
	}
	return next
}

func (s *resumeShellOutput) WriteOutput(id string, stderr bool, p []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tails == nil || len(p) == 0 {
		return
	}
	const limit = 512
	key := resumeShellPipe{id, stderr}
	tail := s.tails[key]
	p = p[max(0, len(p)-limit):]
	keep := min(len(tail), limit-len(p))
	copy(tail, tail[len(tail)-keep:])
	s.tails[key] = append(tail[:keep], p...)
	s.latest = key
}

func (s *resumeShellOutput) FinishOutput(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.tails, resumeShellPipe{id, false})
	delete(s.tails, resumeShellPipe{id, true})
}

func (s *resumeShellOutput) Close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tails = nil
}

func (s *resumeShellOutput) line() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	tail := bytes.TrimRight(s.tails[s.latest], "\r\n")
	text := tail[bytes.LastIndexAny(tail, "\r\n")+1:]
	return statusLine(string(text), 180)
}
