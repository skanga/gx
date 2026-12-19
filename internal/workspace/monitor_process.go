package workspace

import (
	"context"
	"errors"
	"time"

	"gx/internal/model"
	"gx/internal/monitor"
)

// MonitorProcess is the command owned by one monitor. Its caller polls raw
// output and can stop it even after the turn that launched it has returned.
type MonitorProcess struct {
	jobs *shellJobs
	job  *shellJob
}

// StartMonitor executes an already prepared and approved shell run. During
// startup, output remains available for either an early failure or the first poll.
func (a *Action) StartMonitor(ctx context.Context) (*MonitorProcess, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if a.Call.Name != "shell" || a.shell.SessionID != "" || a.shell.TTY || a.install != nil {
		return nil, errors.New("a monitor requires a captured shell command")
	}
	if err := a.checkTarget(); err != nil {
		return nil, err
	}
	jobs := a.workspace.jobs
	j, err := jobs.launch(ctx, a, true)
	if err != nil {
		return nil, err
	}
	m := &MonitorProcess{jobs, j}
	timer := time.NewTimer(2 * time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
	case <-j.done:
	case <-timer.C:
	}
	if err := ctx.Err(); err != nil {
		j.cancel()
		<-j.done
		jobs.retire(j)
		return nil, err
	}
	select {
	case <-j.done:
		delta, result := m.Poll()
		if j.err != nil && j.code < 0 && j.signal == 0 {
			return nil, j.err
		}
		return nil, errors.New(monitor.EarlyExit(delta, *result))
	default:
		return m, nil
	}
}

func (m *MonitorProcess) ID() string { return m.job.id }

// Poll consumes a single output delta. A non-nil result marks the final read.
func (m *MonitorProcess) Poll() (string, *model.CommandResult) {
	j := m.job
	j.mu.Lock()
	defer j.mu.Unlock()
	out := j.output.text()
	j.output = shellOutput{limit: j.output.limit}
	select {
	case <-j.done:
		result := &model.CommandResult{Kind: "command", Command: j.launchCommand, Cwd: j.target}
		if j.code >= 0 {
			code := j.code
			result.ExitCode = &code
		}
		if j.signal != 0 {
			signal := j.signal
			result.Signal = &signal
		}
		m.jobs.retire(j)
		return out, result
	default:
		return out, nil
	}
}

func (m *MonitorProcess) Stop(ctx context.Context) error {
	if err := m.job.stop(ctx, false); err != nil {
		return err
	}
	m.jobs.retire(m.job)
	return nil
}
