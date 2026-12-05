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
	Command, Cwd string
	Timeout      time.Duration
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
	for name, raw := range fields {
		switch name {
		case "action":
			var action string
			if json.Unmarshal(raw, &action) != nil || action != "run" {
				return run, shellProblem("The supported shell action is run.", nil)
			}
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
