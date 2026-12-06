package workspace

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// ShellRun contains the execution inputs shared by planning and retry matching.
type ShellRun struct {
	Force, TTY                      bool
	Chars                           string
	Command, Cwd, Action, SessionID string
	Yield                           time.Duration
	Timeout                         time.Duration
}

func shellProblem(problem string, retry map[string]json.RawMessage) error {
	detail := map[string]any{"code": "invalid_shell_request", "executed": false, "problems": []string{problem}}
	if retry != nil {
		detail["instruction"] = "Call shell once using retry_with exactly."
		detail["retry_with"] = retry
	}
	raw, _ := json.Marshal(map[string]any{"error": detail})
	return errors.New(string(raw))
}

func ParseShellRun(arguments string) (ShellRun, error) {
	var fields map[string]json.RawMessage
	var run ShellRun
	if json.Unmarshal([]byte(arguments), &fields) != nil || fields == nil {
		return run, shellProblem("Shell arguments must be a JSON object.", nil)
	}
	if nested, ok := fields["request"]; ok {
		var inner map[string]json.RawMessage
		if len(fields) != 1 || json.Unmarshal(nested, &inner) != nil || inner == nil {
			return run, shellProblem("Put the action fields together in one object.", nil)
		}
		fields = inner
	}
	run.Action = "run"
	if raw := fields["action"]; raw != nil {
		if json.Unmarshal(raw, &run.Action) != nil {
			return run, shellProblem("action must be text.", nil)
		}
	} else if fields["session_id"] != nil && fields["force"] != nil {
		run.Action = "stop"
	} else if fields["session_id"] != nil && (fields["yield_time_ms"] != nil || fields["chars"] != nil) {
		run.Action = "interact"
	}
	switch run.Action {
	case "run":
		run.Yield = 30 * time.Second
	case "interact", "stop":
		if json.Unmarshal(fields["session_id"], &run.SessionID) != nil || run.SessionID == "" {
			return run, shellProblem("A shell session ID is required.", nil)
		}
		run.Yield = 5 * time.Second
	default:
		return run, shellProblem("Unknown shell action.", nil)
	}
	for name, raw := range fields {
		if name == "action" {
			continue
		}
		if name == "yield_time_ms" && run.Action != "stop" {
			ms, err := strconv.ParseUint(string(raw), 10, 32)
			if err != nil {
				return run, shellProblem("yield_time_ms must be a nonnegative integer.", nil)
			}
			run.Yield = time.Duration(min(ms, 300000)) * time.Millisecond
			continue
		}
		if run.Action != "run" {
			if run.Action == "interact" && name == "chars" {
				if json.Unmarshal(raw, &run.Chars) != nil {
					return run, shellProblem("chars must be text.", nil)
				}
				continue
			}
			if run.Action == "stop" && name == "force" {
				if string(raw) != "true" && string(raw) != "false" {
					return run, shellProblem("force must be a boolean.", nil)
				}
				run.Force = string(raw) == "true"
				continue
			}
			if name == "session_id" || name == "command" && (string(raw) == "null" || string(raw) == `""` || string(raw) == `"null"`) {
				continue
			}
			return run, shellProblem(fmt.Sprintf("Field %.64q is not accepted for %s.", name, run.Action), nil)
		}
		switch name {
		case "tty":
			if string(raw) != "true" && string(raw) != "false" {
				return run, shellProblem("tty must be a boolean.", nil)
			}
			run.TTY = string(raw) == "true"
		case "command":
			if json.Unmarshal(raw, &run.Command) != nil {
				return run, shellProblem("command must be text.", nil)
			}
		case "cwd":
			if string(raw) == "null" || json.Unmarshal(raw, &run.Cwd) != nil {
				return run, shellProblem("cwd must be text.", nil)
			}
		case "timeout_ms":
		default:
			return run, shellProblem(fmt.Sprintf("Field %.64q is not accepted for run.", name), nil)
		}
	}
	if run.Chars != "" {
		run.Yield = min(run.Yield, 30*time.Second)
	} else if run.Action == "interact" {
		run.Yield = max(run.Yield, 5*time.Second)
	}
	if run.Action != "run" {
		return run, nil
	}
	if strings.TrimSpace(run.Command) == "" || len(run.Command) > 65536 {
		return run, shellProblem("command must contain 1-65536 bytes.", nil)
	}
	raw := fields["timeout_ms"]
	if raw == nil {
		return run, nil
	}
	const maxMS = math.MaxInt64 / int64(time.Millisecond)
	ms, err := strconv.ParseUint(string(raw), 10, 64)
	if err != nil || ms == 0 || ms > uint64(maxMS) {
		var quoted string
		if json.Unmarshal(raw, &quoted) == nil {
			if value, e := strconv.ParseUint(quoted, 10, 64); e == nil && value > 0 && value <= uint64(maxMS) && len(arguments) <= 16<<10 {
				fields["action"] = json.RawMessage(`"run"`)
				fields["timeout_ms"] = json.RawMessage(strconv.FormatUint(value, 10))
				return run, shellProblem("timeout_ms must be an integer.", fields)
			}
		}
		return run, shellProblem("timeout_ms must be a positive integer within the supported duration range.", nil)
	}
	run.Timeout = time.Duration(ms) * time.Millisecond
	return run, nil
}

// PermissionCommand identifies a prepared local shell run for a saved fx rule.
func (a *Action) PermissionCommand() (command, execution string, grantable bool) {
	if a.Call.Name != "shell" || a.shell.Action != "run" {
		return "", "", false
	}
	command = a.shell.Command
	// Keep literal commands distinct from fx's encoded placement and environment identities.
	grantable = a.install == nil && !strings.HasPrefix(command, "@fx-placement:") &&
		!strings.HasPrefix(command, "@fx-terminal-env:") && !strings.HasPrefix(command, "@fx-shell-mode:tty:")
	if a.shell.TTY {
		return "@fx-shell-mode:tty:" + command, "tty", grantable
	}
	return command, "foreground", grantable
}
