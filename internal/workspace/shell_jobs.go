package workspace

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"gx/internal/filelock"
	"gx/internal/mcpbridge"
	"gx/internal/model"
)

var mcpCallSlots = make(chan struct{}, 16)

type MCPRoomTimeout time.Duration

func (wait MCPRoomTimeout) Error() string {
	return fmt.Sprintf("gx already runs 16 gx mcp call requests at once in this process, and this one waited %d ms. Nothing ran.", time.Duration(wait).Milliseconds())
}

func reserveMCPCall(ctx context.Context) error {
	wait := 2 * time.Minute
	if ms, err := strconv.ParseUint(os.Getenv("GX_TEST_MCP_CALL_ROOM_WAIT_MS"), 10, 32); err == nil && ms > 0 {
		wait = time.Duration(ms) * time.Millisecond
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case mcpCallSlots <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return MCPRoomTimeout(wait)
	}
}

// ShellOutputObserver receives raw writes from jobs launched during a turn.
// Jobs may outlive the turn. Close detaches their editor output.
type ShellOutputObserver interface {
	WriteOutput(callID string, stderr bool, data []byte)
	FinishOutput(callID string)
	Close()
}

// ShellSteering belongs to a single turn. Only newly started jobs that yield
// for steering follow that turn's cancellation.
type ShellSteering struct {
	Output   ShellOutputObserver
	review   sync.Mutex // Serializes approval prompts and MCP catalog access.
	Call     func(context.Context, string, string) mcpbridge.Reply
	Lookup   func(string, string) (string, error)
	Watch    func() (bool, <-chan struct{})
	detached []*shellJob
}

func (s *ShellSteering) executeCall(ctx context.Context, j *shellJob, req mcpbridge.Request) {
	callCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	stop := context.AfterFunc(j.ctx, cancel)
	defer stop()
	req.Execute(callCtx, func(ctx context.Context, target, args string) mcpbridge.Reply {
		s.review.Lock()
		defer s.review.Unlock()
		if err := ctx.Err(); err != nil {
			return mcpbridge.Reply{Code: 1, Text: err.Error()}
		}
		return s.Call(ctx, target, args)
	})
}

func (s *ShellSteering) StopDetached() {
	var stopped sync.WaitGroup
	for _, job := range s.detached {
		stopped.Add(1)
		go func() {
			defer stopped.Done()
			job.stop(context.Background(), false)
		}()
	}
	stopped.Wait()
}

// Jobs belong to the active conversation. Closing it reaps all captured commands.
type shellJobs struct {
	closing  chan struct{}
	mu       sync.Mutex
	entries  map[string]*shellJob
	finished []*shellJob
}

type shellInput interface {
	io.Writer
	SetWriteDeadline(time.Time) error
}

type shellJob struct {
	monitoring                bool
	endNotice                 string
	timeoutBudget             time.Duration
	stopGrace                 time.Duration
	observer                  ShellOutputObserver
	callID                    string
	stdoutBytes, stderrBytes  int64
	ctx                       context.Context
	bridge                    *mcpbridge.Bridge
	id, target, launchCommand string
	owner                     string
	reviewTail                []byte
	reviewOutputOmitted       bool
	cancel                    context.CancelFunc
	done                      chan struct{}
	started                   chan struct{}
	process                   *os.Process
	stopped                   bool
	forceStopped              bool
	yielded                   bool
	tty                       bool
	input                     shellInput
	writeMu                   sync.Mutex
	mu                        sync.Mutex
	output                    shellOutput
	newReplay                 func() (*os.File, error)
	replay                    *os.File
	replayErr                 error
	delivered                 bool
	signal                    int
	launched                  time.Time
	lastOutput, sampledAt     time.Time
	quietLimit                time.Duration
	baselineTimer             *time.Timer
	activity                  shellActivity
	duration                  time.Duration
	code                      int
	err                       error
}

func (j *shellJob) Write(p []byte) (int, error) { return j.writeOutput(p, false) }

type shellStderr struct{ job *shellJob }

func (w shellStderr) Write(p []byte) (int, error) { return w.job.writeOutput(p, true) }

func (j *shellJob) writeOutput(p []byte, stderr bool) (int, error) {
	if j.observer != nil && len(p) > 0 {
		j.observer.WriteOutput(j.callID, stderr, p)
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if stderr {
		j.stderrBytes += int64(len(p))
	} else {
		j.stdoutBytes += int64(len(p))
	}
	if len(p) > 0 {
		if j.tty {
			const limit = 2048
			j.reviewOutputOmitted = j.reviewOutputOmitted || len(j.reviewTail)+len(p) > limit
			chunk := p[max(0, len(p)-limit):]
			keep := min(len(j.reviewTail), limit-len(chunk))
			copy(j.reviewTail, j.reviewTail[len(j.reviewTail)-keep:])
			j.reviewTail = append(j.reviewTail[:keep], chunk...)
		}
		j.noteOutput(time.Now())
	}
	if j.newReplay != nil && j.replayErr == nil {
		if j.replay == nil && j.output.total+int64(len(p)) > outputLimit {
			j.beginReplay(j.output.text())
		}
		if j.replay != nil && j.replayErr == nil {
			_, j.replayErr = j.replay.Write(p)
		}
	}
	return j.output.Write(p)
}

func (j *shellJob) beginReplay(previous string) {
	j.replay, j.replayErr = j.newReplay()
	if j.replayErr == nil {
		_, j.replayErr = io.WriteString(j.replay, previous)
	}
}

// Seal a delivered delta before its handle enters a tool result. Discard
// incomplete files on write failure or when their command is abandoned.
func (j *shellJob) finishReplay(publish bool) (string, error) {
	f, err := j.replay, j.replayErr
	j.replay, j.replayErr = nil, nil
	if f == nil {
		return "", err
	}
	if publish && err == nil {
		err = f.Sync()
		if err == nil {
			err = filelock.SyncDir(filepath.Dir(f.Name()))
		}
	}
	err = errors.Join(err, f.Close())
	if !publish || err != nil {
		return "", errors.Join(err, os.Remove(f.Name()))
	}
	return filepath.Base(f.Name()), nil
}
func (j *shellJob) discardReplay() {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.finishReplay(false)
}

// HasShellHandle includes completed commands whose results can still be polled.
func (w *Workspace) HasShellHandle(id string) bool {
	return w != nil && w.jobs != nil && w.jobs.get(id) != nil
}

func (s *shellJobs) get(id string) *shellJob {
	s.mu.Lock()
	defer s.mu.Unlock()
	if j := s.entries[id]; j != nil {
		return j
	}
	for _, j := range s.finished {
		if j.id == id {
			return j
		}
	}
	return nil
}

// ShellReceiver is a snapshot for review of input going to an owned terminal.
type ShellReceiver struct {
	SessionID, LaunchCommand, Cwd string
	UntrustedOutputTail           string
	OutputOmitted                 bool
}

// ShellInputEnded means that the prepared target lost its ability to
// accept input. Retain the job so a read-only poll can collect its output.
type ShellInputEnded struct{ ID string }

func (e *ShellInputEnded) Error() string {
	return fmt.Sprintf("Session %s is no longer running, so it can't take input. Nothing was sent. Start a new session, or read the old session's final output with an interact call that sends no input.", model.SafeCallText(e.ID, 1024))
}

func (a *Action) ReviewReceiver() (*ShellReceiver, error) {
	j := a.workspace.jobs.get(a.shell.SessionID)
	if j == nil {
		return nil, &ShellInputEnded{a.shell.SessionID}
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if !j.tty {
		return nil, nil
	}
	select {
	case <-j.done:
		return nil, &ShellInputEnded{j.id}
	default:
	}
	if j.stopped {
		return nil, &ShellInputEnded{j.id}
	}
	return &ShellReceiver{SessionID: j.id, LaunchCommand: j.launchCommand, Cwd: j.target, UntrustedOutputTail: string(j.reviewTail), OutputOmitted: j.reviewOutputOmitted}, nil
}

func (s *shellJobs) start(ctx context.Context, a *Action) (string, error) {
	j, err := s.launch(ctx, a, false)
	if err != nil {
		return "", err
	}
	return s.collect(ctx, a, j, nil, true)
}

func (s *shellJobs) launch(ctx context.Context, a *Action, monitoring bool) (*shellJob, error) {
	var key [16]byte
	if _, err := rand.Read(key[:]); err != nil {
		return nil, err
	}
	// The command outlives the individual tool call once it yields. Preserve
	// any configured outer deadline for the lifetime of the child.
	parent := context.WithoutCancel(ctx)
	deadline, hasDeadline := ctx.Deadline()
	if timeout := a.shell.Timeout; timeout > 0 || (!monitoring && !a.shell.TTY && a.workspace.DefaultShellTimeout != nil) {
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
	j := &shellJob{ctx: child, owner: a.workspace.ShellOwner, id: "shell-" + base64.RawURLEncoding.EncodeToString(key[:]), launched: time.Now(), target: a.Target, launchCommand: a.shell.Command, newReplay: a.workspace.NewShellReplay, tty: a.shell.TTY, cancel: cancel, done: make(chan struct{}), started: make(chan struct{})}
	if monitoring {
		j.monitoring = true
		j.output.limit = 1 << 20
		j.newReplay = nil
	}
	if a.providerLaunch != nil {
		j.stopGrace = time.Duration(a.workspace.sandbox.GraceMS) * time.Millisecond
		j.timeoutBudget = a.shell.Timeout
	}
	if steering := a.workspace.ShellSteering; steering != nil {
		j.observer, j.callID = steering.Output, a.Call.ID
	}
	if !monitoring && a.workspace.ShellSteering != nil && a.workspace.ShellSteering.Lookup != nil && a.providerLaunch == nil && len(a.direct) == 0 {
		var err error
		j.bridge, err = mcpbridge.New()
		if err != nil {
			cancel()
			return nil, err
		}
	}
	j.quietLimit = quietLimit()
	s.mu.Lock()
	if s.closing != nil || len(s.entries) >= 64 {
		closing := s.closing != nil
		s.mu.Unlock()
		cancel()
		j.bridge.Close()
		if closing {
			return nil, errors.New("the shell session is closing")
		}
		return nil, errors.New("shell session limit reached; collect or stop a previous command")
	}
	if s.entries == nil {
		s.entries = make(map[string]*shellJob)
	}
	j.mu.Lock()
	j.noteOutput(j.launched)
	j.mu.Unlock()
	s.entries[j.id] = j
	s.mu.Unlock()
	go func() {
		defer close(j.done)
		defer j.bridge.Close()
		defer cancel()
		j.code, j.err = a.runTo(child, j)
		if j.observer != nil {
			j.observer.FinishOutput(j.callID)
		}
		j.duration = time.Since(j.launched)
		j.mu.Lock()
		if j.baselineTimer != nil {
			j.baselineTimer.Stop()
			j.baselineTimer = nil
		}
		j.mu.Unlock()
	}()
	return j, nil
}

// Remember terminal outcomes for subsequent polls without consuming live job slots.
func (s *shellJobs) retire(j *shellJob) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.entries[j.id] != j {
		return
	}
	delete(s.entries, j.id)
	if !j.yielded {
		return
	}
	const retained = 32
	if len(s.finished) == retained {
		s.finished = s.finished[1:]
	}
	s.finished = append(s.finished, j)
}

// RunningShellJobs reports whether ending the host would stop a command.
func (w *Workspace) RunningShellJobs() bool {
	if w == nil || w.jobs == nil {
		return false
	}
	w.jobs.mu.Lock()
	defer w.jobs.mu.Unlock()
	return len(w.jobs.entries) != 0
}

// ShellJobsBlockRestart allows an update to stop monitors. Their session
// record lets the resumed agent decide which commands it still needs.
func (w *Workspace) ShellJobsBlockRestart() bool {
	if w == nil || w.jobs == nil {
		return false
	}
	w.jobs.mu.Lock()
	defer w.jobs.mu.Unlock()
	for _, j := range w.jobs.entries {
		if !j.monitoring {
			return true
		}
	}
	return false
}

func (w *Workspace) HasShellJob(id string) bool {
	return w != nil && w.jobs != nil && w.jobs.get(id) != nil
}

// ShellLaunchCommand returns the command that started a session owned by this agent.
func (w *Workspace) ShellLaunchCommand(id, owner string) string {
	if w.jobs != nil {
		if j := w.jobs.get(id); j != nil && j.owner == owner {
			return j.launchCommand
		}
	}
	return ""
}

type UnknownShellSession struct{ ID string }

func (e *UnknownShellSession) Error() string { return fmt.Sprintf("unknown shell session %q", e.ID) }

func (j *shellJob) stop(ctx context.Context, force bool) error {
	select {
	case <-j.done:
	case <-j.started:
		select {
		case <-j.done:
			return nil
		default:
		}
		j.mu.Lock()
		if force && !j.forceStopped && j.stopGrace > 0 {
			j.forceStopped = true
			j.endNotice = "gx: force stop: the remote command may still run in the sandbox"
		}
		j.stopped = true
		process := j.process
		j.mu.Unlock()
		if !force && terminateShell(process) == nil {
			grace := j.stopGrace
			if grace == 0 {
				grace = 700 * time.Millisecond
			}
			timer := time.NewTimer(grace)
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
		return ctx.Err()
	}
	return nil
}

func (s *shellJobs) control(ctx context.Context, a *Action) (string, error) {
	req := a.shell
	j := s.get(req.SessionID)
	if j == nil {
		return "", errors.New("shell session no longer exists")
	}
	if j.monitoring {
		return "", fmt.Errorf("%s is a monitor. Its output arrives as messages. Read the output_file named in a message for the log. Use the monitor tool with action=stop and id=%s to end it.", j.id, j.id)
	}
	if req.Action == "stop" {
		if err := j.stop(ctx, req.Force); err != nil {
			return "", err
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
			return "", &ShellInputEnded{j.id}
		case <-ctx.Done():
			return "", ctx.Err()
		}
		select {
		case <-j.done:
			return "", &ShellInputEnded{j.id}
		default:
		}
		n, err := j.writeInput(ctx, req.Chars)
		if err != nil {
			return "", fmt.Errorf("shell input accepted %d bytes: %w", n, err)
		}
		accepted = &n
	}
	return s.collect(ctx, a, j, accepted, false)
}
func (s *shellJobs) collect(ctx context.Context, a *Action, j *shellJob, accepted *int, started bool) (string, error) {
	wait, steering := a.shell.Yield, a.workspace.ShellSteering
	a.CommandResult, a.CommandFailed = nil, false
	timer := time.NewTimer(wait)
	defer timer.Stop()
	var grace <-chan time.Time
	var changed <-chan struct{}
	if steering != nil && wait > time.Second {
		t := time.NewTimer(time.Second)
		defer t.Stop()
		grace = t.C
	}
	steered := false
	var requests <-chan mcpbridge.Request
	if j.bridge != nil && steering != nil && steering.Lookup != nil {
		requests = j.bridge.Requests
	}
	// Each accepted request holds the follower until its reply is written.
	const maxWaiting = 64
	finished := make(chan struct{}, maxWaiting)
	pending := 0
waiting:
	for {
		incoming := requests
		if pending == maxWaiting {
			incoming = nil
		}

		select {
		case <-ctx.Done():
			break waiting
		case <-finished:
			pending--
			continue
		case req := <-incoming:
			select {
			case <-j.done:
				req.Respond("", errors.New("The shell command has ended."))
				break waiting
			default:
			}
			if req.Verb == "call" && steering.Call != nil {
				pending++
				go func() {
					defer func() { finished <- struct{}{} }()
					steering.executeCall(ctx, j, req)
				}()
				continue
			}
			steering.review.Lock()
			text, err := steering.Lookup(req.Verb, req.Target)
			steering.review.Unlock()
			req.Respond(text, err)
			continue
		case <-j.done:
			break waiting
		case <-timer.C:
			if steering != nil && wait > 0 {
				steered, _ = steering.Watch()
			}
			break waiting
		case <-grace:
			grace = nil
		case <-changed:
		}
		steered, changed = steering.Watch()
		if steered {
			break
		}
	}
	for pending > 0 {
		<-finished
		pending--
	}
	cancelErr := ctx.Err()
	if cancelErr != nil {
		if !started {
			return "", cancelErr
		}
		if cancelErr == context.Canceled && j.stopGrace > 0 {
			// Give the provider time to stop its remote command after an interrupt.
			_ = j.stop(context.WithoutCancel(ctx), false)
		} else {
			j.cancel()
			<-j.done
		}
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	if cancelErr != nil {
		if j.output.total == 0 {
			s.retire(j)
			j.finishReplay(false)
			return "", cancelErr
		}
		if j.replay == nil && j.newReplay != nil && j.replayErr == nil {
			j.beginReplay(j.output.text())
		}
	}
	result := struct {
		State           string  `json:"state"`
		ID              *string `json:"session_id"`
		Backend         string  `json:"backend"`
		Persistence     string  `json:"persistence"`
		Output          string  `json:"output"`
		Delta           string  `json:"output_delta"`
		Truncated       bool    `json:"truncated"`
		OutputTruncated bool    `json:"output_truncated"`
		Code            *int    `json:"exit_code"`
		Signal          int     `json:"signal,omitempty"`
		Error           string  `json:"error,omitempty"`
		TerminalSafe    bool    `json:"output_terminal_safe,omitempty"`
		FullOutput      string  `json:"full_output_handle,omitempty"`
		ReplayError     string  `json:"replay_error,omitempty"`
		Advice          string  `json:"retry_guidance,omitempty"`
		Accepted        *int    `json:"accepted_bytes"`
		Duration        *int64  `json:"duration_ms,omitempty"`
		Quiet           *int64  `json:"quiet_ms,omitempty"`
		SteeringNotice  string  `json:"steering_notice,omitempty"`
		QuietNotice     string  `json:"quiet_notice,omitempty"`
		Notice          string  `json:"notice,omitempty"`
		Running         *int64  `json:"running_ms,omitempty"`
	}{Backend: "captured", Persistence: "process", Accepted: accepted, Output: j.output.text(), Truncated: j.output.total > outputLimit}
	if safe, escaped := shellDisplay(result.Output); escaped {
		// A short binary delta still needs a replay to preserve the original bytes.
		if j.replay == nil && j.newReplay != nil && j.replayErr == nil && !result.Truncated {
			j.beginReplay(result.Output)
		}
		result.Output, result.TerminalSafe = safe, true
	}
	result.Delta, result.OutputTruncated = result.Output, result.Truncated
	if j.tty {
		result.Backend, result.Persistence = "tty", "session"
	}
	select {
	case <-j.done:
		s.retire(j)
		result.State = "completed"
		ms := j.duration.Milliseconds()
		result.Duration = &ms
		if code := j.code; code >= 0 {
			result.Code = &code
		}
		result.Signal = j.signal
		meta := &model.CommandResult{Kind: "command", Command: j.launchCommand, Cwd: j.target, ExitCode: result.Code,
			DurationMS: ms, StdoutBytes: j.stdoutBytes, StderrBytes: j.stderrBytes, Truncated: result.Truncated,
			TimedOut: errors.Is(j.err, context.DeadlineExceeded), OutputIncomplete: errors.Is(j.err, exec.ErrWaitDelay)}
		if signal := j.signal; signal != 0 {
			meta.Signal = &signal
		}
		meta.Indeterminate = j.process != nil && j.code < 0 && j.signal == 0 && j.err != nil
		if j.process != nil || j.code >= 0 {
			a.CommandResult = meta
			a.CommandFailed = meta.Indeterminate || a.shell.Action != "stop" &&
				(meta.OutputIncomplete || meta.TimedOut || j.stopped || j.signal != 0 || j.code > 0)
		}
		switch {
		case cancelErr != nil:
			result.State, result.Error = "stopped", cancelErr.Error()
		case j.stopped || errors.Is(j.err, context.Canceled):
			result.State = "stopped"
		case (j.tty || j.stopGrace > 0) && errors.Is(j.err, context.DeadlineExceeded):
			result.Error = "TimeoutExpired"
			if j.timeoutBudget > 0 {
				j.endNotice = fmt.Sprintf("gx: timed out after %d ms", j.timeoutBudget.Milliseconds())
				j.timeoutBudget = 0
			}
		case j.err != nil:
			j.finishReplay(false)
			return result.Output, j.err
		default:
			result.Advice = shellFailureAdvice(j.code, result.Output, !j.delivered && !result.Truncated)
		}
	default:
		if steered {
			result.SteeringNotice = "New steering arrived, so this call returned while the command keeps running. Read the steering first. The session stays yours: use interact with this session_id to follow it, or stop to end it."
			if started {
				steering.detached = append(steering.detached, j)
			}
		}
		j.yielded = true
		result.State = "running"
		if !j.tty {
			now := time.Now()
			running, quiet := now.Sub(j.launched).Milliseconds(), now.Sub(j.lastOutput).Milliseconds()
			result.Running, result.Quiet = &running, &quiet
			if now.Sub(j.lastOutput) >= j.quietLimit {
				previous := j.sampleActivity()
				result.QuietNotice = quietNotice(now.Sub(j.lastOutput), previous, j.activity)
			}
		}
	}
	if j.yielded {
		result.ID = &j.id
	}
	handle, replayErr := j.finishReplay(true)
	result.FullOutput = handle
	if a.CommandResult != nil && handle != "" {
		a.CommandResult.OutputFile = &handle
	}
	if replayErr != nil {
		result.ReplayError = "Exact output could not be saved: " + replayErr.Error()
	}
	if started {
		result.Notice = a.placementNotice
		if a.providerLaunch == nil {
			if startup := startupCache.takeResultNotice(); startup != "" {
				if result.Notice != "" {
					result.Notice += "\n"
				}
				result.Notice += startup
			}
		}
	}
	if j.endNotice != "" {
		result.Notice = strings.TrimPrefix(result.Notice+"\n"+j.endNotice, "\n")
		j.endNotice = ""
	}
	raw, err := json.Marshal(result)
	j.delivered = j.delivered || j.output.total > 0
	j.output = shellOutput{}
	if err != nil {
		return "", err
	}
	return string(raw), cancelErr
}

// RebindShellReplays keeps live commands writing into the open session's replay store.
func (w *Workspace) RebindShellReplays(create func() (*os.File, error)) {
	if w == nil || w.jobs == nil {
		return
	}
	w.jobs.mu.Lock()
	jobs := make([]*shellJob, 0, len(w.jobs.entries))
	for _, j := range w.jobs.entries {
		if !j.monitoring {
			jobs = append(jobs, j)
		}
	}
	w.jobs.mu.Unlock()
	for _, j := range jobs {
		j.mu.Lock()
		j.newReplay = create
		j.mu.Unlock()
	}
}

// CloseShellJobs gives each command a chance to stop before releasing its session.
func (w *Workspace) CloseShellJobs() { w.closeShellJobs(false) }

// TerminateShellJobs reaps commands immediately when the host process exits.
func (w *Workspace) TerminateShellJobs() { w.closeShellJobs(true) }

func (w *Workspace) closeShellJobs(force bool) {
	if w == nil || w.jobs == nil {
		return
	}
	s := w.jobs
	s.mu.Lock()
	if s.closing != nil {
		done := s.closing
		s.mu.Unlock()
		<-done
		return
	}
	s.closing = make(chan struct{})
	defer close(s.closing)
	jobs := s.entries
	s.entries = nil
	s.finished = nil
	s.mu.Unlock()
	var stopped sync.WaitGroup
	for _, j := range jobs {
		stopped.Add(1)
		go func() {
			defer stopped.Done()
			if !force {
				select {
				case <-j.started:
					_ = j.stop(context.Background(), false)
				default:
					// Cancel startup work before it launches a process.
					j.cancel()
				}
			} else {
				j.cancel()
			}
			<-j.done
			j.discardReplay()
		}()
	}
	stopped.Wait()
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
	n, err := j.input.Write([]byte(chars))
	if !stop() {
		<-interrupted
	}
	if err != nil && ctx.Err() != nil {
		err = ctx.Err()
	}
	return n, err
}
