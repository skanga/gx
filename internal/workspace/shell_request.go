package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"gx/internal/model"
)

// ShellRun contains the execution inputs shared by planning and retry matching.
type ShellRun struct {
	Runner                          string `json:",omitempty"`
	Force, TTY                      bool
	Reload                          bool `json:",omitempty"`
	Chars                           string
	Profile                         string `json:",omitempty"`
	ShellPath                       string `json:",omitempty"`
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

type shellActionSpec struct {
	required string
	fields   []string
}

var shellActions = map[string]shellActionSpec{
	"run":      {"command", []string{"runner", "command", "cwd", "profile", "shell", "tty", "yield_time_ms", "timeout_ms", "reload"}},
	"interact": {"session_id", []string{"session_id", "chars", "yield_time_ms"}},
	"stop":     {"session_id", []string{"session_id", "force"}},
}

func shellFields(arguments string) (map[string]json.RawMessage, string, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(arguments), &fields) != nil || fields == nil {
		return nil, "", shellProblem("Shell arguments must be a JSON object.", nil)
	}
	if nested, ok := fields["request"]; ok {
		var inner map[string]json.RawMessage
		arguments = string(nested)
		if nested[0] == '"' {
			if err := json.Unmarshal(nested, &arguments); err != nil {
				return nil, "", err
			}
		}
		if len(fields) != 1 || json.Unmarshal([]byte(arguments), &inner) != nil || inner == nil {
			return nil, "", shellProblem("Put the action fields together in one object.", nil)
		}
		fields = inner
	}
	removeShellPlaceholders(fields)
	return fields, arguments, nil
}

// NormalizeShellArguments projects an inferred action into the recorded call
// so hooks, approval, execution and provider replay see the same request.
func NormalizeShellArguments(arguments string) string {
	fields, object, err := shellFields(arguments)
	if err != nil {
		return arguments
	}
	if fields["action"] == nil {
		if action := inferShellAction(fields); action != "" {
			return `{"action":"` + action + `",` + strings.TrimSpace(object)[1:]
		}
	}
	return object
}

// NormalizeShellCall retains the submitted bytes used by exact terminal-control rules.
func NormalizeShellCall(call model.Call) model.Call {
	normalized := NormalizeShellArguments(call.Arguments)
	if normalized != call.Arguments {
		if run, err := ParseShellRun(normalized); err == nil && run.SessionID != "" {
			call.OriginalControlArgs = call.Arguments
		}
		call.Arguments = normalized
	}
	return call
}

// PrepareShellPermission previews job controls independently of a live job.
// Command runs still resolve their directory and execution environment.
func (w *Workspace) PrepareShellPermission(ctx context.Context, call model.Call) (*Action, error) {
	run, err := ParseShellRun(call.Arguments)
	if err != nil {
		return nil, err
	}
	if run.SessionID != "" {
		return &Action{Call: call, workspace: w, Target: call.Name, shell: run}, nil
	}
	return w.Prepare(ctx, call)
}

func knownShellField(name string) bool {
	for _, spec := range shellActions {
		if slices.Contains(spec.fields, name) {
			return true
		}
	}
	return false
}

func removeShellPlaceholders(fields map[string]json.RawMessage) {
	for name, raw := range fields {
		if !knownShellField(name) {
			continue
		}
		var value string
		if string(raw) == "null" || name != "runner" && raw[0] == '"' && json.Unmarshal(raw, &value) == nil &&
			strings.EqualFold(strings.Trim(value, " \t\n\r\v\f"), "null") {
			delete(fields, name)
		}
	}
}

func emptyShellField(name string, raw json.RawMessage) bool {
	return name != "runner" && (string(raw) == `""` || string(raw) == "false") && knownShellField(name)
}

func (spec shellActionSpec) fits(fields map[string]json.RawMessage, allowEmpty bool) bool {
	if fields[spec.required] == nil {
		return false
	}
	for name, raw := range fields {
		if !slices.Contains(spec.fields, name) && !(allowEmpty && emptyShellField(name, raw)) {
			return false
		}
	}
	return true
}

// Match the supplied fields first so that empty chars still select interact
// and false force still selects stop. A bare session ID selects neither.
func inferShellAction(fields map[string]json.RawMessage) string {
	for _, allowEmpty := range []bool{false, true} {
		match := ""
		for action, spec := range shellActions {
			if spec.fits(fields, allowEmpty) {
				if match != "" {
					return ""
				}
				match = action
			}
		}
		if match != "" {
			return match
		}
	}
	return ""
}

func ParseShellRun(arguments string) (ShellRun, error) {
	var run ShellRun
	fields, _, err := shellFields(arguments)
	if err != nil {
		return run, err
	}
	if raw := fields["action"]; raw != nil {
		if json.Unmarshal(raw, &run.Action) != nil {
			return run, shellProblem("action must be text.", nil)
		}
	} else {
		run.Action = inferShellAction(fields)
		if run.Action == "" {
			return run, shellProblem("action is required.", nil)
		}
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
		if name == "action" || emptyShellField(name, raw) && !slices.Contains(shellActions[run.Action].fields, name) {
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
			if name == "session_id" {
				continue
			}
			return run, shellProblem(fmt.Sprintf("Field %.64q is not accepted for %s.", name, run.Action), nil)
		}
		switch name {
		case "runner":
			if json.Unmarshal(raw, &run.Runner) != nil || run.Runner != "remote" && run.Runner != "local" {
				return run, shellProblem(`runner must be "local" or "remote"`, nil)
			}
		case "profile":
			if json.Unmarshal(raw, &run.Profile) != nil || run.Profile != "clean" && run.Profile != "user" {
				return run, shellProblem("profile must be clean or user.", nil)
			}
		case "shell": // Checked after tty and profile have been decoded.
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
		case "reload":
			if string(raw) != "true" && string(raw) != "false" {
				return run, shellProblem("reload must be a boolean.", nil)
			}
			run.Reload = string(raw) == "true"
		case "timeout_ms":
		default:
			return run, shellProblem(fmt.Sprintf("Field %.64q is not accepted for run.", name), nil)
		}
	}
	if raw := fields["shell"]; raw != nil && run.Action == "run" {
		if err := run.selectExecutable(raw); err != nil {
			return run, err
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

// SandboxPlacement reports the effective provider target for an approval.
func (a *Action) SandboxPlacement() string {
	if a.providerLaunch != nil {
		return a.providerLaunch.Placement
	}
	return ""
}

// ShellApprovalRevision binds a remembered command to the startup files it was approved with.
func (a *Action) ShellApprovalRevision() (uint64, bool) {
	return a.shellEpoch, !a.shell.Reload
}

// ShellStartup returns the prepared startup profile and executable.
func (a *Action) ShellStartup() (string, string) {
	return a.shell.Profile, a.shell.ShellPath
}

// LegacyShellAction reproduces the shell used by a saved rule from before
// an omitted profile selected the user login shell.
func (a *Action) LegacyShellAction() *Action {
	if !a.implicitProfile {
		return nil
	}
	previous := *a
	previous.implicitProfile = false
	previous.shell.Profile = ""
	previous.shell.ShellPath = ""
	return &previous
}

// PermissionCommand identifies a prepared local shell run for a saved fx rule.
func (a *Action) PermissionCommand() (command, execution string, grantable bool) {
	if a.Call.Name != "shell" || a.shell.Action != "run" {
		return "", "", false
	}
	command = a.shell.Command
	// Keep literal commands distinct from fx's encoded placement and environment identities.
	grantable = !a.shell.Reload && a.install == nil && !strings.HasPrefix(command, "@fx-placement:") &&
		!strings.HasPrefix(command, "@fx-terminal-env:") && !strings.HasPrefix(command, "@fx-shell-mode:tty:")
	if a.shell.Profile != "" {
		command = fmt.Sprintf("@fx-terminal-env:%s:%d:%s::%s", a.shell.Profile, len(a.shell.ShellPath), a.shell.ShellPath, command)
	}
	if a.shell.TTY {
		return "@fx-shell-mode:tty:" + command, "tty", grantable
	}
	if a.providerLaunch != nil {
		command = a.providerLaunch.PermissionPrefix + command
	}
	return command, "foreground", grantable
}
