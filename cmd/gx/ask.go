package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/charmbracelet/x/term"
	"gx/internal/agent"
	"gx/internal/attachment"
	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/provider"
	"gx/internal/session"
	"gx/internal/workspace"
)

type askOptions struct {
	placement                                               workspace.ToolPlacement
	contextLimits                                           workspace.ContextLimits
	imagePaths                                              []string
	json, events, quiet, noSave, promptPermissions, noColor bool
	resume, system                                          string
	timeout                                                 uint
}

func (o *askOptions) flags(f *flag.FlagSet) {
	f.Func("image", "attach an image file (repeatable)", func(path string) error { o.imagePaths = append(o.imagePaths, path); return nil })
	f.BoolFunc("json", "write one JSON result", func(string) error { o.json = true; o.events = false; return nil })
	f.BoolFunc("stream-events", "stream lifecycle events as JSON lines", func(string) error { o.json = false; o.events = true; return nil })
	f.BoolVar(&o.quiet, "quiet", false, "suppress assistant text")
	f.BoolVar(&o.noSave, "no-save", false, "keep the conversation in memory")
	f.BoolVar(&o.promptPermissions, "prompt-permissions", false, "allow approval prompts on terminal stdin")
	f.StringVar(&o.resume, "resume", "", "continue last or a session ID")
	f.StringVar(&o.system, "system", "", "replace the base system prompt")
	f.UintVar(&o.timeout, "timeout", 0, "per-shell-command time limit in seconds")
	f.BoolVar(&o.noColor, "no-color", false, "disable terminal colors")
}

type askCall struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}
type askResult struct {
	Output   string      `json:"output"`
	Final    string      `json:"final_output"`
	Exit     int         `json:"exit_code"`
	Model    string      `json:"model"`
	Resolved *string     `json:"resolved_provider"`
	Session  string      `json:"session_id"`
	Steps    int         `json:"steps"`
	Calls    []askCall   `json:"tool_calls"`
	Usage    model.Usage `json:"usage"`
	Error    string      `json:"error,omitempty"`
	Partial  bool        `json:"partial,omitempty"`
	Notices  []string    `json:"notices"`
}

type askSignal struct{ sig syscall.Signal }

func (e askSignal) Error() string { return e.sig.String() }
func (e askSignal) Unwrap() error {
	if e.sig == syscall.SIGINT {
		return context.Canceled
	}
	return agent.ErrSessionClosing
}

func askContext() (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(context.Background())
	signals := make(chan os.Signal, 1)
	watched := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) {
		watched = append(watched, syscall.SIGHUP)
	}
	signal.Notify(signals, watched...)
	done := make(chan struct{})
	go func() {
		defer close(done)
		select {
		case sig := <-signals:
			cancel(askSignal{sig.(syscall.Signal)})
		case <-ctx.Done():
		}
	}()
	return ctx, func() { signal.Stop(signals); cancel(nil); <-done }
}

type askFailure struct {
	code int
	err  error
}

func (e *askFailure) Error() string { return e.err.Error() }

func (o askOptions) run(args []string, storage string, client *provider.Client, mode, effort string, fast *bool) error {
	result := askResult{Calls: []askCall{}, Notices: []string{}}
	writeResult := func() error {
		if o.events {
			return json.NewEncoder(os.Stdout).Encode(struct {
				Type string `json:"type"`
				askResult
			}{"result", result})
		}
		if o.json {
			return json.NewEncoder(os.Stdout).Encode(result)
		}
		return nil
	}
	fail := func(code int, label string, err error) error {
		result.Exit, result.Error = code, label
		result.Partial = result.Output != "" && result.Final == ""
		if e := writeResult(); e != nil {
			return e
		}
		return &askFailure{code, err}
	}
	if o.noSave && o.resume != "" {
		return fail(2, "InvalidArguments", errors.New("--no-save and --resume cannot be combined"))
	}
	if uint64(o.timeout) > uint64((1<<63-1)/int64(time.Second)) {
		return fail(2, "InvalidArguments", errors.New("shell timeout out of range"))
	}
	stdinTTY := term.IsTerminal(os.Stdin.Fd())
	prompt := strings.Join(args, " ")
	if len(args) == 0 && !stdinTTY {
		data, err := io.ReadAll(os.Stdin)
		if err != nil {
			return fail(1, "ReadError", err)
		}
		prompt = string(data)
	}
	if strings.TrimSpace(prompt) == "" {
		return fail(2, "MissingPrompt", errors.New("ask requires a prompt argument or piped input"))
	}
	images, err := attachment.LoadImages(".", o.imagePaths)
	if err != nil {
		return fail(1, err.Error(), err)
	}
	cwd, err := os.Getwd()
	if err != nil {
		return fail(1, "WorkspaceError", err)
	}
	repo := repositoryRoot(cwd)
	w, err := workspace.OpenConfigured(repo, client.AuthPath, storage, cwd)
	if err != nil {
		return fail(1, "WorkspaceError", err)
	}
	warnProjectSettings("gx ask:")
	for _, warning := range w.SettingsWarnings {
		fmt.Fprintln(os.Stderr, "gx:", warning)
	}
	maps.Copy(w.Placement, o.placement)
	w.ContextLimits.Apply(o.contextLimits)
	var s *session.Session
	switch {
	case o.noSave:
		s = session.NewEphemeral(repo)
	case o.resume == "" || o.resume == "last":
		s, err = session.Open(storage, repo, o.resume == "last")
	default:
		s, err = session.OpenID(storage, repo, o.resume)
	}
	if err != nil {
		return fail(1, "SessionError", err)
	}
	defer s.Close()
	if effort == "" && o.resume == "" {
		effort = w.DefaultEffort
	}
	if effort != "" {
		if err = s.SetEffort(effort); err != nil {
			return fail(1, "SessionError", err)
		}
	}
	if client.Model == "" {
		client.Model = s.SavedModel(client.ConnectionID())
		if client.Model == "" {
			client.Model, err = profile.Model(storage, client.ConnectionID())
			if err != nil {
				return fail(1, "ConfigError", err)
			}
			if client.Model != "" {
				if err = s.SetModel(client.ConnectionID(), client.Model); err != nil {
					return fail(1, "SessionError", err)
				}
			}
		}
	}
	defaultFast, _, err := profile.BoolSetting(storage, profile.FastSetting)
	if err != nil {
		return fail(1, "ConfigError", err)
	}
	client.FastMode = func() bool { return s.FastMode(fast, defaultFast) }
	client.ReasoningEffort = s.ReasoningEffort
	if err = s.TrackLive(client.Model); err != nil {
		return fail(1, "SessionError", err)
	}
	result.Session = s.ID()
	result.Model = client.Model
	ctx, stop := askContext()
	defer stop()
	plain := !o.json && !o.events && !o.quiet
	var display *askTerminal
	if plain && term.IsTerminal(os.Stdout.Fd()) {
		display = &askTerminal{out: os.Stdout}
		display.header(client.Model, s.ReasoningEffort(), client.FastMode(), !o.noColor && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb")
		defer display.finishLine()
	}
	in := bufio.NewReader(os.Stdin)
	confirm := func(ctx context.Context, question string) (string, error) {
		if !stdinTTY || (!plain && !o.promptPermissions) {
			return "", agent.ErrApprovalUnavailable
		}
		if display != nil {
			display.finishLine()
		}
		fmt.Fprint(os.Stderr, question, "\nAllow? [y/N] ")
		answer := make(chan string, 1)
		go func() { line, _ := in.ReadString('\n'); answer <- strings.TrimSpace(line) }()
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case line := <-answer:
			return line, nil
		}
	}
	a := agent.Agent{Profile: storage, Session: s, Provider: client, Workspace: w, Mode: mode, SystemPrompt: o.system, ShellTimeout: time.Duration(o.timeout) * time.Second, Confirm: confirm, Print: func(string) {}}
	a.SkillDiagnostic = func(message string) { fmt.Fprint(os.Stderr, message) }
	encoder := json.NewEncoder(os.Stdout)
	var writeErr error
	if o.events {
		writeErr = encoder.Encode(map[string]string{"type": "turn_start", "model": client.Model, "provider": client.Protocol, "session_id": s.ID()})
	}
	a.ToolEvent = func(call model.Call, status string) {
		var args struct{ Path, Command, Query string }
		_ = json.Unmarshal([]byte(call.Arguments), &args)
		target := args.Path
		if call.Name == "shell" {
			target = args.Command
		} else if call.Name == "search" {
			target = args.Query
		}
		if display != nil {
			display.tool(askToolLabel(call.Name, target), status)
		} else if status == "started" {
			fmt.Fprintf(os.Stderr, "[%s] %s\n", printableSetting(call.Name), printableSetting(target))
		}
		if !o.events || writeErr != nil {
			return
		}
		event := map[string]string{"call_id": call.ID, "name": call.Name}
		if status == "started" {
			event["type"] = "tool_start"
			event["target"] = target
		} else {
			event["type"] = "tool_end"
			event["status"] = status
		}
		writeErr = encoder.Encode(event)
		if writeErr != nil {
			stop()
		}
	}
	var output strings.Builder
	a.AssistantText = func(v string) {
		output.WriteString(v)
		if display != nil {
			display.text(v)
		} else if plain {
			fmt.Fprint(os.Stdout, v)
		}
	}
	start := len(s.Messages())
	opStart := len(s.Operations())
	if writeErr != nil {
		return writeErr
	}
	err = a.RunWithImages(ctx, prompt, images)
	if writeErr != nil {
		return writeErr
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	result.Output = output.String()
	for _, m := range s.Messages()[start:] {
		if m.Role != "assistant" {
			continue
		}
		if len(m.Calls) == 0 {
			result.Final = m.Content
		} else {
			result.Steps++
		}
		if m.Usage != nil {
			addCount(&result.Usage.Input, m.Usage.Input)
			addCount(&result.Usage.Output, m.Usage.Output)
			addCount(&result.Usage.CacheRead, m.Usage.CacheRead)
			addCount(&result.Usage.CacheWrite, m.Usage.CacheWrite)
		}
	}
	for _, op := range s.Operations()[opStart:] {
		status := "error"
		if op.Status == "completed" {
			status = "success"
		}
		result.Calls = append(result.Calls, askCall{op.Call.Name, status})
	}
	if errors.Is(err, agent.ErrStepLimit) {
		result.Notices = append(result.Notices, err.Error())
		return fail(1, "StepLimit", err)
	}
	if errors.Is(err, agent.ErrApprovalUnavailable) {
		return fail(1, "NonInteractivePermissionRequired", err)
	}
	if err != nil {
		return fail(1, "RequestFailed", err)
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	return writeResult()
}
func addCount(total **int64, count *int64) {
	if count != nil {
		if *total == nil {
			*total = new(int64)
		}
		if *count > math.MaxInt64-**total {
			**total = math.MaxInt64
		} else {
			**total += *count
		}
	}
}
