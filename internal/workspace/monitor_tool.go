package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"gx/internal/model"
	"gx/internal/monitor"
)

type monitorInput struct{ action, label, id string }

func (w *Workspace) prepareMonitor(ctx context.Context, call model.Call) (*Action, error) {
	if w.Monitors == nil {
		return nil, errors.New("monitor is not available here: only the terminal UI's main agent runs monitors.")
	}
	return w.PrepareMonitorPermission(ctx, call)
}

// PrepareMonitorPermission identifies the action without requiring a live monitor manager.
func (w *Workspace) PrepareMonitorPermission(ctx context.Context, call model.Call) (*Action, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal([]byte(call.Arguments), &fields); err != nil || fields == nil {
		if !json.Valid([]byte(call.Arguments)) {
			return nil, errors.New("monitor arguments must be valid JSON")
		}
		return nil, errors.New("monitor arguments must be an object")
	}
	input := &monitorInput{}
	var command string
	for _, field := range []struct {
		name string
		dest *string
	}{{"action", &input.action}, {"command", &command}, {"label", &input.label}, {"id", &input.id}} {
		raw, ok := fields[field.name]
		if !ok {
			if field.name == "action" {
				return nil, errors.New(`monitor requires string field "action"`)
			}
			continue
		}
		if (field.name == "action" && string(raw) == "null") || json.Unmarshal(raw, field.dest) != nil {
			return nil, fmt.Errorf("monitor field %q must be a string", field.name)
		}
	}
	a := &Action{workspace: w, Call: call, Target: call.Name, monitor: input}
	switch input.action {
	case "list":
		a.Routine = true
	case "stop":
		if input.id == "" {
			return nil, errors.New("monitor stop requires the id that start returned")
		}
	case "start":
		if err := validateMonitorCommand(command); err != nil {
			return nil, err
		}
		if !w.AllowsAgentTool("shell") {
			return nil, errors.New("shell is disabled for this agent")
		}
		args, err := json.Marshal(map[string]any{"command": command, "yield_time_ms": 0})
		if err != nil {
			return nil, err
		}
		// Review the effective shell command, including placement, using the
		// same action that will launch it. The session records the monitor call.
		shell, err := w.prepare(ctx, model.Call{ID: call.ID, Name: "shell", Arguments: string(args)}, nil, nil)
		if err != nil {
			return nil, err
		}
		if input.label == "" {
			input.label = command
		}
		input.label = monitor.CommandLabel(input.label)
		shell.monitor = input
		return shell, nil
	default:
		return nil, errors.New("monitor field \"action\" must be start, list, or stop")
	}
	return a, nil
}

func validateMonitorCommand(command string) error {
	if strings.Trim(command, " \t\r\n") == "" {
		return errors.New("monitor start requires a command")
	}
	if len(command) > 4096 {
		return errors.New("monitor command is longer than 4096 bytes: put it in a script and run that")
	}
	return nil
}

func (a *Action) executeMonitor(ctx context.Context) (string, error) {
	m := a.workspace.Monitors
	switch a.monitor.action {
	case "list":
		return m.List(), nil
	case "stop":
		text, err := m.Stop(ctx, a.monitor.id)
		if err == nil {
			_ = m.SaveRecord()
		}
		return text, err
	default:
		label := a.monitor.label
		id, err := m.Start(ctx, a, label)
		if err != nil {
			return "", err
		}
		// Persist before returning the ID. Poll retries if storage is unavailable.
		_ = m.SaveRecord()
		return fmt.Sprintf("Monitor %s (%s) started. Output arrives at most once every %d seconds. While delivery is blocked, the newest %d messages wait and older ones are dropped. Use read_file on the output_file named in a message for the current log. The previous log has a .1 suffix. Together they retain the newest 4 to 8 MiB once rotation begins. Stop it with action=stop and id=%s.", id, label, monitor.EventGap/time.Second, monitor.MaxHeld, id), nil
	}
}

var monitorTool = model.Tool{
	Name:        "monitor",
	Description: "Watch CI checks, logs, deployments, or health checks. Start the monitor before checking the job yourself. It sends new output as messages at most once every 10 seconds and reports when the command ends. Use shell for a one-time result. Monitors end when gx exits and can be started again after restart.",
	Parameters: map[string]any{"type": "object", "properties": map[string]any{
		"action":  map[string]any{"type": "string", "enum": []string{"start", "list", "stop"}},
		"command": map[string]string{"type": "string", "description": "Shell command to run for start."},
		"label":   map[string]string{"type": "string", "description": "Short name for the monitor."},
		"id":      map[string]string{"type": "string", "description": "Monitor ID returned by start."},
	}, "required": []string{"action"}, "additionalProperties": false},
}
