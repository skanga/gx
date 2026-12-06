package agent

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"

	"runtime"
	"slices"
	"strings"
	"time"

	"gx/internal/gateway"
	"gx/internal/profile"
	"gx/internal/subprocess"
)

var ErrCompactHookBlocked = errors.New("Compaction blocked by hook.")

type hookOutput struct {
	buf   bytes.Buffer
	limit int
}

func (b *hookOutput) Write(p []byte) (int, error) {
	n := len(p)
	_, err := b.buf.Write(p[:min(n, max(0, b.limit-b.buf.Len()))])
	return n, err
}

func runCompactHook(ctx context.Context, h profile.Hook, root, sessionID string, payload []byte) (stdout, stderr string, err error) {
	bounded, cancel := context.WithTimeout(ctx, time.Duration(h.TimeoutMS)*time.Millisecond)
	defer cancel()
	var cmd *exec.Cmd
	switch {
	case len(h.Argv) > 0:
		cmd = exec.CommandContext(bounded, h.Argv[0], h.Argv[1:]...)
	case runtime.GOOS == "windows":
		cmd = exec.CommandContext(bounded, "cmd.exe", "/d", "/s", "/c", h.Command)
	default:
		cmd = exec.CommandContext(bounded, "/bin/sh", "-c", h.Command)
	}
	cmd.Dir = root
	cmd.Env = append(os.Environ(), "AI_AGENT=gx", "GX_PROJECT_DIR="+root, "GX_SESSION_ID="+sessionID, "GX_HOOK_EVENT="+h.Event, "FX_PROJECT_DIR="+root, "FX_SESSION_ID="+sessionID, "FX_HOOK_EVENT="+h.Event, "CLAUDE_PROJECT_DIR="+root)
	cmd.Stdin = bytes.NewReader(payload)
	out, diag := hookOutput{limit: 1 << 20}, hookOutput{limit: 64 << 10}
	cmd.Stdout, cmd.Stderr = &out, &diag
	subprocess.Configure(cmd)
	cmd.WaitDelay = time.Second
	err = cmd.Run()
	if bounded.Err() != nil {
		err = bounded.Err()
	}
	return out.buf.String(), strings.TrimSpace(diag.buf.String()), err
}

func (a *Agent) compactHooks(ctx context.Context, event, trigger string, removed, size int) (string, error) {
	if a.Profile == "" {
		return "", nil
	}
	enabled, err := profile.HooksEnabled(a.Profile)
	if err != nil || !enabled {
		return "", err
	}
	list, err := profile.LoadHooks(a.Profile, a.Workspace.LaunchDirectory)
	if err != nil {
		return "", err
	}
	if !list.Enabled {
		return "", nil
	}
	payload := map[string]any{"session_id": a.Session.ID(), "transcript_path": a.Session.TranscriptPath(), "cwd": list.Workspace, "hook_event_name": event, "fx_surface": a.HookSurface, "permission_mode": a.PermissionMode(), "trigger": trigger}
	if event == "PreCompact" {
		payload["custom_instructions"] = nil
	} else {
		payload["removed_turns"] = removed
		payload["summary_bytes"] = size
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	var instructions []string
	for _, h := range list.Hooks {
		if h.Event != event || !h.Matches(trigger) || (h.Status != "trusted" && h.Status != "changed") {
			continue
		}
		// An earlier hook may change the next hook's file or revoke its approval.
		current, err := profile.LoadHooks(a.Profile, a.Workspace.LaunchDirectory)
		if err != nil {
			return "", err
		}
		if !current.Enabled {
			break
		}
		index := slices.IndexFunc(current.Hooks, func(other profile.Hook) bool { return other.File == h.File && other.ID == h.ID })
		if index < 0 {
			continue
		}
		h = current.Hooks[index]
		if h.Event != event || !h.Matches(trigger) || (h.Status != "trusted" && h.Status != "changed") {
			continue
		}
		reason := ""
		if h.Status == "changed" {
			reason = fmt.Sprintf("hook %s changed since you trusted this folder. Run gx hook trust to review it.", h.ID)
		} else {
			out, diag, err := runCompactHook(ctx, h, list.Workspace, a.Session.ID(), raw)
			if ctx.Err() != nil {
				return "", ctx.Err()
			}
			var exit *exec.ExitError
			var reply struct {
				Decision, Reason   string
				HookSpecificOutput struct{ AdditionalContext string }
			}
			if err != nil {
				if errors.As(err, &exit) && exit.ExitCode() == 2 || h.OnFailure == "block" {
					reason = diag
					if reason == "" {
						reason = err.Error()
					}
				}
			} else if out = strings.TrimSpace(out); !(strings.HasPrefix(out, "{") && strings.HasSuffix(out, "}")) {
				if out != "" {
					instructions = append(instructions, out)
				}
			} else if json.Unmarshal([]byte(out), &reply) == nil {
				if reply.Decision == "block" {
					reason = reply.Reason
					if reason == "" {
						reason = "blocked by " + h.ID
					}
				}
				if reply.HookSpecificOutput.AdditionalContext != "" {
					instructions = append(instructions, reply.HookSpecificOutput.AdditionalContext)
				}
			}
		}
		if reason != "" && event == "PreCompact" {
			msg := "A hook blocked this compaction: " + reason
			if a.HookNotice != nil {
				a.HookNotice("warning", msg)
			} else if a.Print != nil {
				a.Print(gateway.SafeLine(msg) + "\n")
			}
			return "", ErrCompactHookBlocked
		}
	}
	return strings.Join(instructions, "\n"), nil
}
