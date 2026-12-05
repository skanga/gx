package workspace

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"
)

// Jobs belong to the active conversation. Closing it reaps all captured commands.
type shellJobs struct {
	mu      sync.Mutex
	entries map[string]*shellJob
}
type shellJob struct {
	id, target string
	cancel     context.CancelFunc
	done       chan struct{}
	started    chan struct{}
	process    *os.Process
	stopped    bool
	tty        bool
	input      *os.File
	writeMu    sync.Mutex
	mu         sync.Mutex
	output     limitedOutput
	code       int
	err        error
}

func (j *shellJob) Write(p []byte) (int, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.output.Write(p)
}
func (s *shellJobs) get(id string) *shellJob {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.entries[id]
}
func (s *shellJobs) start(ctx context.Context, a *Action) (string, error) {
	var key [16]byte
	if _, err := rand.Read(key[:]); err != nil {
		return "", err
	}
	// The command outlives the individual tool call once it yields. Preserve
	// any configured outer deadline for the lifetime of the child.
	parent := context.WithoutCancel(ctx)
	deadline, hasDeadline := ctx.Deadline()
	if timeout := a.shell.Timeout; timeout > 0 {
		if d := time.Now().Add(timeout); !hasDeadline || d.Before(deadline) {
			deadline, hasDeadline = d, true
		}
	}
	var child context.Context
	var cancel context.CancelFunc
	if hasDeadline {
		child, cancel = context.WithDeadline(parent, deadline)
	} else {
		child, cancel = context.WithCancel(parent)
	}
	j := &shellJob{id: "shell-" + hex.EncodeToString(key[:]), target: a.Target, tty: a.shell.TTY, cancel: cancel, done: make(chan struct{}), started: make(chan struct{})}
	s.mu.Lock()
	if len(s.entries) >= 64 {
		s.mu.Unlock()
		cancel()
		return "", errors.New("shell session limit reached; collect or stop a previous command")
	}
	if s.entries == nil {
		s.entries = make(map[string]*shellJob)
	}
	s.entries[j.id] = j
	s.mu.Unlock()
	go func() {
		defer close(j.done)
		defer cancel()
		j.code, j.err = a.runTo(child, j)
	}()
	result, err := s.collect(ctx, j, a.shell.Yield, nil)
	if ctx.Err() != nil {
		cancel()
		<-j.done
		s.remove(j.id)
		return "", ctx.Err()
	}
	return result, err
}
func (s *shellJobs) remove(id string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.entries, id)
}
func (s *shellJobs) control(ctx context.Context, req ShellRun) (string, error) {
	j := s.get(req.SessionID)
	if j == nil {
		return "", errors.New("shell session no longer exists")
	}
	if req.Action == "stop" {
		select {
		case <-j.done:
		case <-j.started:
			select {
			case <-j.done:
				return s.collect(ctx, j, 0, nil)
			default:
			}
			j.mu.Lock()
			j.stopped = true
			j.mu.Unlock()
			if !req.Force && terminateShell(j.process) == nil {
				timer := time.NewTimer(700 * time.Millisecond)
				select {
				case <-j.done:
				case <-timer.C:
				case <-ctx.Done():
				}
				timer.Stop()
			}
			j.cancel()
			<-j.done
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	var accepted *int
	if req.Chars != "" {
		if !j.tty {
			return "", errors.New("shell input requires a tty session")
		}
		select {
		case <-j.started:
		case <-j.done:
			return "", errors.New("terminal session has ended")
		case <-ctx.Done():
			return "", ctx.Err()
		}
		n, err := j.writeInput(ctx, req.Chars)
		if err != nil {
			return "", fmt.Errorf("shell input accepted %d bytes: %w", n, err)
		}
		accepted = &n
	}
	return s.collect(ctx, j, req.Yield, accepted)
}
func (s *shellJobs) collect(ctx context.Context, j *shellJob, wait time.Duration, accepted *int) (string, error) {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-j.done:
	case <-timer.C:
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	var code *int
	var id *string
	state := "running"
	select {
	case <-j.done:
		s.remove(j.id)
		state = "completed"
		code = &j.code
		if j.stopped || errors.Is(j.err, context.Canceled) {
			state = "stopped"
		} else if j.err != nil {
			return j.output.buf.String(), j.err
		}
	default:
		id = &j.id
	}
	output := j.output.buf.String()
	backend := "captured"
	if j.tty {
		backend = "tty"
	}
	result, err := json.Marshal(map[string]any{"state": state, "session_id": id, "exit_code": code, "output": output, "output_delta": output, "output_truncated": j.output.truncated, "truncated": j.output.truncated, "backend": backend, "accepted_bytes": accepted, "persistence": "process"})
	j.output = limitedOutput{}
	return string(result), err
}
func (w *Workspace) CloseShellJobs() {
	if w == nil || w.jobs == nil {
		return
	}
	s := w.jobs
	s.mu.Lock()
	jobs := s.entries
	s.entries = nil
	s.mu.Unlock()
	for _, j := range jobs {
		j.cancel()
	}
	for _, j := range jobs {
		<-j.done
	}
}

func (j *shellJob) writeInput(ctx context.Context, chars string) (int, error) {
	j.writeMu.Lock()
	defer j.writeMu.Unlock()
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	// A child can stop reading. Bound the write and wake it on interruption.
	if err := j.input.SetWriteDeadline(time.Now().Add(20 * time.Second)); err != nil {
		return 0, err
	}
	interrupted := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { j.input.SetWriteDeadline(time.Now()); close(interrupted) })
	n, err := j.input.WriteString(chars)
	if !stop() {
		<-interrupted
	}
	if err != nil && ctx.Err() != nil {
		err = ctx.Err()
	}
	return n, err
}
