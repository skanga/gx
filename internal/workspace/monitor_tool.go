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
	var fields map[string]*string
	if err := json.Unmarshal([]byte(call.Arguments), &fields); err != nil {
		return nil, err
	}
	for key, v := range fields {
		switch key {
		case "action", "command", "label", "id":
		default:
			return nil, fmt.Errorf("unknown monitor field %q", key)
		}
		if v == nil {
			return nil, fmt.Errorf("monitor field %q must be a string", key)
		}
	}
	get := func(key string) string {
		if v := fields[key]; v != nil {
			return *v
		}
		return ""
	}
	input := &monitorInput{action: get("action"), label: get("label"), id: get("id")}
	a := &Action{workspace: w, Call: call, Target: w.Root, monitor: input}
	switch input.action {
	case "list":
		a.Routine = true
	case "stop":
		if input.id == "" {
			return nil, errors.New("monitor stop requires the id that start returned")
		}
	case "start":
		command := get("command")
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
		shell, err := w.Prepare(ctx, model.Call{ID: call.ID, Name: "shell", Arguments: string(args)})
		if err != nil {
			return nil, err
		}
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
		if label == "" {
			label = a.ShellCommand()
		}
		label = monitor.CommandLabel(label)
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
	Description: "Start, list, or stop a command that reports output to the conversation.",
	Parameters: map[string]any{"type": "object", "properties": map[string]any{
		"action":  map[string]any{"type": "string", "enum": []string{"start", "list", "stop"}},
		"command": map[string]string{"type": "string", "description": "Shell command to run for start."},
		"label":   map[string]string{"type": "string", "description": "Short name for the monitor."},
		"id":      map[string]string{"type": "string", "description": "Monitor ID returned by start."},
	}, "required": []string{"action"}, "additionalProperties": false},
}
