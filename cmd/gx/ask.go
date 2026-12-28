package main

import (
	"bytes"
	"cmp"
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
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/charmbracelet/x/term"
	"gx/internal/agent"
	"gx/internal/attachment"
	"gx/internal/debugtrace"
	"gx/internal/gateway"
	"gx/internal/mcp"
	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/provider"
	"gx/internal/session"
	"gx/internal/terminal"
	"gx/internal/webfetch"
	"gx/internal/workspace"
)

type askOverrides struct {
	placement                    workspace.ToolPlacement
	sessionTitles, cacheWarming  *bool
	theme                        string
	hooks, sandbox               *bool
	effort                       string
	fast, ultra, strict, context *bool
	limits                       map[string]uint64
}

func (o *askOverrides) set(raw string) error {
	key, value, ok := strings.Cut(raw, "=")
	if !ok || key == "" {
		return errors.New("--config needs key=value, such as --config fast_mode=on")
	}
	if tool, ok := strings.CutPrefix(key, "tool_placement."); ok {
		if !profile.IsMovableTool(tool) {
			return askSettingError(key)
		}
		if !strings.EqualFold(value, "direct") && !strings.EqualFold(value, "toolbox") {
			return fmt.Errorf("invalid value for %s: %s (use toolbox or direct)", key, value)
		}
		return o.placement.Set(tool + "=" + value)
	}
	if chord, ok := strings.CutPrefix(key, "shortcuts."); ok && chord != "" {
		return fmt.Errorf("can't change %s with --config; shortcuts are saved with gx config set, never for one run", key)
	}
	if slices.Contains(strings.Fields(configBoolKeys), key) {
		return o.setBool(key, value)
	}
	switch key {
	case "effort":
		v, err := model.ParseEffort(value)
		if err != nil {
			return fmt.Errorf("invalid value for effort: %s (use auto or an effort name such as high)", value)
		}
		o.effort = v
	case profile.StepSetting, profile.ToolBytesSetting, profile.CompactSetting:
		n, err := parseConfigLimit(key, value)
		if err != nil {
			return err
		}
		if o.limits == nil {
			o.limits = make(map[string]uint64)
		}
		o.limits[key] = n
	case "theme":
		if !profile.ValidThemeName(value) {
			return fmt.Errorf("invalid value for theme: %s (use off for the terminal's own colors, fx for the default palette, light, dark, a built-in theme from /theme, or a theme from the profile themes directory or an enabled mod)", value)
		}
		o.theme = value
	case profile.UpdateChannel:
		_, err := profile.ParseUpdateChannel(value)
		return err
	case "experimental.google", "experimental.mods":
		return fmt.Errorf("can't change %s with --config; this setting is saved with gx config set, never for one run", key)
	case "sandbox_team", "sandbox_project":
		return fmt.Errorf("can't change %s with --config; the sandbox destination is saved with gx config set, never for one run", key)
	default:
		return askSettingError(key)
	}
	return nil
}

// Headless requests accept the same boolean preferences as config set. Only
// preferences consumed by a one-shot turn need state in this host.
func (o *askOverrides) setBool(key, value string) error {
	enabled := value == "on" || value == "true"
	if !enabled && value != "off" && value != "false" {
		return fmt.Errorf("invalid value for %s: %s (use true or false)", key, value)
	}
	switch key {
	case profile.CacheWarming:
		o.cacheWarming = &enabled
	case profile.SessionTitles:
		o.sessionTitles = &enabled
	case profile.SandboxExecution:
		o.sandbox = &enabled
	case "experimental.hooks":
		o.hooks = &enabled
	case "fast_mode":
		o.fast = &enabled
	case "ultrafast_mode":
		o.ultra = &enabled
	case "provider_strict":
		o.strict = &enabled
	case "context":
		o.context = &enabled
	}
	return nil
}

func askSettingError(key string) error {
	head, _, nested := strings.Cut(key, ".")
	names := configKeys(false)
	top := slices.DeleteFunc(slices.Clone(names), func(name string) bool { return strings.Contains(name, ".") })
	slices.Sort(top)
	if !slices.Contains(top, head) {
		return unknownName("setting", head, nearestName(head, top, 2))
	}
	if nested && !slices.Contains([]string{"context_limits", "models", "permission", "providers", "shortcuts", "tool_placement", "workspaces"}, head) && !slices.Contains(names, key) {
		children := slices.DeleteFunc(names, func(name string) bool { return !strings.HasPrefix(name, head+".") })
		return unknownName("setting", key, nearestName(key, children, 2))
	}
	hint, known := inspectedSettings[head]
	settings := configSettingsPath("~/.gx")
	switch head {
	case "model", "models", "codex_model", "grok_model":
		hint = "use /model in a session"
	case "provider":
		hint = "use gx provider <name>"
	case profile.CredentialSource:
		hint = "use gx login"
	case profile.ReviewModelSetting:
		hint = "edit " + settings + ", or set GX_REVIEW_MODEL for one run"
	case "context_limits":
		hint = "use --context-limit for one run, or edit " + settings
	case "provider_order":
		hint = "use --provider-order for one run, or edit " + settings
	case "sound", "status_line", "experimental", "prompt_history":
		switch key {
		case "sound":
			hint = "set sound.attention_required, sound.max, or sound.turn_end"
		case "status_line":
			hint = "set status_line.context, status_line.session, or status_line.workspace"
		case "experimental":
			hint = "set experimental.hooks, experimental.monitor, or experimental.sandbox_execution"
		case "prompt_history":
			hint = "set prompt_history.enabled"
		case profile.WorkspaceCaptureSetting:
			hint = "edit " + settings
		}
	case "skill_symlink_authorities":
		hint = "edit " + settings
	case "tool_placement":
		hint = "set tool_placement.<tool> to toolbox or direct, for one of " + strings.Join(profile.MovableTools(), ", ")
	case "shortcuts":
		hint = "set shortcuts.<chord> to a command such as /fast or a model preset, or unset it"
	}
	if known && hint == "" {
		hint = "edit " + settings
	}
	if hint != "" {
		return fmt.Errorf("can't change %s with --config; %s", key, hint)
	}
	return unknownName("setting", key, "")
}

func (o askOverrides) apply(w *workspace.Workspace) {
	if o.sandbox != nil {
		w.ConfigureSandbox(*o.sandbox)
	}
	maps.Copy(w.Placement, o.placement)
	if o.context != nil {
		w.OmitInstructions = !*o.context
	}
	if o.strict != nil && profile.RoutingEnvironment().Strict == nil {
		w.Routing.Strict = o.strict
	}
	for key, n := range o.limits {
		if _, ok := profile.ParseLimit(key, strings.TrimSpace(os.Getenv(profile.LimitEnv(key)))); ok {
			continue
		}
		switch key {
		case profile.StepSetting:
			w.MaxAgentSteps = n
		case profile.ToolBytesSetting:
			w.MaxToolResultBytes = n
		case profile.CompactSetting:
			w.AutoCompactPercent = n
		}
	}
}

type askOptions struct {
	missingHome                                             bool
	overrides                                               askOverrides
	finalReply                                              *string
	explicitProvider                                        string
	providerFlag                                            bool
	directories                                             profile.DirectoryLaunch
	placement                                               workspace.ToolPlacement
	contextLimits                                           workspace.ContextLimits
	imagePaths                                              []string
	json, events, quiet, noSave, promptPermissions, noColor bool
	resumeLast                                              bool
	resume, system                                          string
	timeout                                                 *time.Duration
}

func (o *askOptions) flags(f *flag.FlagSet) {
	f.Func("config", "override a setting for this request (key=value, repeatable)", func(raw string) error {
		if err := o.overrides.set(raw); err != nil {
			return errors.New(escapeTranscript(err.Error(), false))
		}
		return nil
	})
	f.Func("image", "attach an image file (repeatable)", func(path string) error { o.imagePaths = append(o.imagePaths, path); return nil })
	f.BoolFunc("json", "write one JSON result", func(string) error { o.json = true; o.events = false; return nil })
	f.BoolFunc("stream-events", "stream lifecycle events as JSON lines", func(string) error { o.json = false; o.events = true; return nil })
	f.BoolVar(&o.quiet, "quiet", false, "suppress assistant text")
	f.BoolVar(&o.noSave, "no-save", false, "keep the conversation in memory")
	f.BoolVar(&o.promptPermissions, "prompt-permissions", false, "allow approval prompts on terminal stdin")
	f.Func("resume", "continue last, a session ID or an absolute session folder", func(value string) error {
		o.resume = strings.Trim(value, " \t\r\n")
		if o.resume == "" {
			return errors.New("--resume requires last, a session ID or an absolute session folder")
		}
		o.resumeLast = o.resume == "last"
		if filepath.IsAbs(o.resume) {
			id, err := session.IDFromFolder("", o.resume)
			if err != nil {
				return err
			}
			o.resume = id
		}
		return nil
	})
	f.StringVar(&o.system, "system", "", "replace the base system prompt")
	f.Func("timeout", "default time limit for captured shell commands in seconds", func(raw string) error {
		digits := raw
		if len(digits) > 0 && (digits[0] == '+' || digits[0] == '-') {
			digits = digits[1:]
		}
		seconds, err := strconv.ParseUint(strings.ReplaceAll(digits, "_", ""), 10, strconv.IntSize)
		if err != nil || strings.HasPrefix(digits, "_") || strings.HasSuffix(digits, "_") || strings.HasPrefix(raw, "-") && seconds != 0 || seconds > uint64(^uint(0))/1000 {
			return fmt.Errorf("invalid value for --timeout: %s", printableSetting(raw))
		}
		timeout := time.Duration(math.MaxInt64)
		if seconds <= uint64(math.MaxInt64/int64(time.Second)) {
			timeout = time.Duration(seconds) * time.Second
		}
		o.timeout = &timeout
		return nil
	})
	f.BoolVar(&o.noColor, "no-color", false, "disable terminal colors")
}

// Ask accepts options between prompt words. Consume each option's value before
// looking for output flags, including when a value itself starts with a dash.
func (o *askOptions) parseFlags(cli *flag.FlagSet, args []string) error {
	if slices.Contains(args, "--help") || slices.Contains(args, "-h") {
		return flag.ErrHelp
	}
	var prompt []string
	var firstErr error
	for i := 0; i < len(args); i++ {
		word := args[i]
		if word == "--" {
			prompt = append(prompt, args[i+1:]...)
			break
		}
		if word == "-" || !strings.HasPrefix(word, "-") {
			prompt = append(prompt, word)
			continue
		}
		key, value, attached := strings.Cut(strings.TrimPrefix(strings.TrimPrefix(word, "-"), "-"), "=")
		if key == "add-dir" || key == "no-additional-dirs" || key == "context-limit" || key == "tool-placement" {
			if firstErr == nil {
				example := "--" + key
				if key == "add-dir" {
					example += " <path>"
				} else if key != "no-additional-dirs" {
					example += " <spec>"
				}
				firstErr = fmt.Errorf("unknown flag --%s; it goes before the command: gx %s ask", key, example)
			}
			continue
		}
		f := cli.Lookup(key)
		if !askFlagAfterCommand(key) {
			if firstErr == nil {
				firstErr = fmt.Errorf("unknown flag --%s for gx ask", key)
			}
			continue
		}
		if f == nil {
			if firstErr == nil {
				if word == "-help" {
					return flag.ErrHelp
				}
				if key == "resume-id" {
					firstErr = errors.New("--resume-id was removed; use --resume <id>")
				} else {
					firstErr = unknownFlag(word, registeredFlags(cli))
				}
			}
			continue
		}
		b, ok := f.Value.(interface{ IsBoolFlag() bool })
		if ok && b.IsBoolFlag() {
			if attached {
				if firstErr == nil {
					firstErr = fmt.Errorf("--%s doesn't take a value", key)
				}
				continue
			}
			value = "true"
		} else if !attached {
			if i+1 == len(args) {
				if firstErr == nil {
					firstErr = fmt.Errorf("%s needs a value", word)
				}
				break
			}
			i++
			value = args[i]
		}
		if firstErr == nil || key == "json" || key == "stream-events" {
			var err error
			value, err = askFlagValue(key, value)
			if err == nil {
				err = cli.Set(key, value)
				if err != nil && (key == "effort" || key == "provider-order") {
					err = fmt.Errorf("invalid value for --%s: %s", key, printableSetting(value))
				}
			}
			if err != nil && firstErr == nil {
				firstErr = err
			}
		}
	}
	if firstErr != nil {
		return o.inputFailure(2, "InvalidAskArgs", firstErr.Error())
	}
	return cli.Parse(append([]string{"--"}, prompt...))
}

func askFlagValue(key, raw string) (string, error) {
	switch key {
	case "resume":
		if strings.TrimSpace(raw) != "" {
			return raw, nil
		}
	case "provider":
		if profile.ValidProviderName(raw) {
			return raw, nil
		}
	case "mode", "permission-mode":
		if mode := profile.CanonicalPermissionMode(raw); mode != "" {
			return mode, nil
		}
	case "model":
		if model := strings.Trim(raw, " \t\r\n"); model != "" {
			return model, nil
		}
	default:
		return raw, nil
	}
	return "", fmt.Errorf("invalid value for --%s: %s", key, printableSetting(raw))
}

type askCall struct {
	Name          string               `json:"name"`
	Status        string               `json:"status"`
	Action        string               `json:"action,omitempty"`
	Error         *askShellError       `json:"error,omitempty"`
	CommandResult *model.CommandResult `json:"command_result,omitempty"`
	Question      string               `json:"question,omitempty"`
	WebFetch      *webfetch.Completion `json:"web_fetch,omitempty"`
}

type askShellError struct {
	Category string `json:"category"`
	Code     string `json:"code"`
}

type askSubagentUsage struct {
	Name  *string     `json:"name"`
	ID    string      `json:"id"`
	Usage model.Usage `json:"usage"`
}

type askResult struct {
	ServedModel    string             `json:"served_model,omitempty"`
	Recovery       *model.RetryStatus `json:"recovery,omitempty"`
	Output         string             `json:"output"`
	Final          string             `json:"final_output"`
	Exit           int                `json:"exit_code"`
	Model          string             `json:"model"`
	Resolved       *string            `json:"resolved_provider"`
	Session        string             `json:"session_id"`
	Steps          int                `json:"steps"`
	Calls          []askCall          `json:"tool_calls"`
	Usage          model.Usage        `json:"usage"`
	Subagents      []askSubagentUsage `json:"subagents,omitempty"`
	Error          string             `json:"error,omitempty"`
	Partial        bool               `json:"partial,omitempty"`
	Notices        []askNotice        `json:"notices"`
	NoticesDropped int                `json:"notices_dropped,omitempty"`
}

// Child workers share this reporter and finish before the caller renders the result.
func (r *askResult) childUsageReporter() func(string, string, *model.Usage) {
	var mu sync.Mutex
	indices := make(map[string]int)
	return func(id, name string, usage *model.Usage) {
		mu.Lock()
		defer mu.Unlock()
		index, ok := indices[id]
		if !ok {
			if usage != nil {
				return
			}

			index = len(r.Subagents)
			indices[id] = index
			entry := askSubagentUsage{ID: id}
			if name != "" {
				entry.Name = &name
			}
			r.Subagents = append(r.Subagents, entry)
		}
		r.Subagents[index].Usage.Add(usage)
	}
}

type askNotice struct {
	Topic string `json:"topic"`
	Tone  string `json:"tone"`
	Text  string `json:"text"`
}

func (r *askResult) recordNotice(topic, tone, text string) {
	if len(r.Notices) >= 100 {
		r.NoticesDropped++
		return
	}
	r.Notices = append(r.Notices, askNotice{topic, tone, askTextPrefix(text, 2000)})
}

func askTextPrefix(text string, limit int) string {
	if len(text) <= limit {
		return text
	}
	for limit > 0 && !utf8.RuneStart(text[limit]) {
		limit--
	}
	return strings.Clone(text[:limit])
}

// A closed stdout pipe should return EPIPE to the writer so the session can
// record the interrupted turn before the process exits.
func catchAskSIGPIPE() func() {
	pipe := make(chan os.Signal, 1)
	signal.Notify(pipe, syscall.SIGPIPE)
	return func() { signal.Stop(pipe) }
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
			cause := error(terminal.ExitSignal(sig.(syscall.Signal)))
			if sig != os.Interrupt {
				cause = errors.Join(cause, agent.ErrSessionClosing)
			}
			cancel(cause)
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

// Renderers can issue several small writes for a single model delta. Cancel the
// running turn as soon as any of those writes loses its terminal.
type askOutput struct {
	file   *os.File
	cancel context.CancelCauseFunc
}

type askWriteError struct{ error }

func (e *askWriteError) Unwrap() error { return e.error }

func (out askOutput) Fd() uintptr { return out.file.Fd() }

func (out askOutput) Write(p []byte) (int, error) {
	n, err := out.file.Write(p)
	if err != nil {
		if errors.Is(err, syscall.EPIPE) {
			err = errors.Join(errReported, &askFailure{141, err})
		} else if errors.Is(err, syscall.EIO) && terminalHungUp(out.file) {
			err = errTerminalHangup
		} else if out.file == os.Stdout {
			err = &askWriteError{err}
		}
		if out.cancel != nil {
			out.cancel(err)
		}
	}
	return n, err
}

func (o askOptions) writeResult(result askResult) error {
	if o.events {
		return json.NewEncoder(askOutput{file: os.Stdout}).Encode(struct {
			Type string `json:"type"`
			askResult
		}{"result", result})
	}
	if o.json {
		return json.NewEncoder(askOutput{file: os.Stdout}).Encode(result)
	}
	return nil
}

func (o askOptions) inputFailure(code int, label, message string) error {
	if !o.json {
		fmt.Fprintln(os.Stderr, "gx ask:", message)
		if code == 2 && label != "UnknownConfiguredProvider" {
			fmt.Fprintln(os.Stderr, "usage:", askUsage)
		}
	}
	err := o.writeResult(askResult{Exit: code, Error: label, Calls: []askCall{}, Notices: []askNotice{}})
	if err != nil {
		return err
	}
	return errors.Join(errReported, &askFailure{code, errors.New(message)})
}

func (o askOptions) checkCredentials(client *provider.Client, storage string) error {
	message := client.MissingCredentialHelp(storage)
	if message == "" {
		return nil
	}
	if o.json {
		fmt.Fprintln(os.Stderr, "gx ask:", message)
	}
	return o.inputFailure(1, "MissingCredentials", message)
}

func (o askOptions) run(args []string, storage string, client *provider.Client, names []string, newClient func(string) *provider.Client, mode, effort string, fast, ultra *bool) (runErr error) {
	result := askResult{Calls: []askCall{}, Notices: []askNotice{}}
	recordNotice := func(topic, tone, text string) {
		if o.json || o.events {
			result.recordNotice(topic, tone, text)
		}
	}
	fail := func(code int, label string, err error) error {
		result.Exit, result.Error = code, label
		result.Partial = result.Output != "" && result.Final == ""
		if e := o.writeResult(result); e != nil {
			return e
		}
		return &askFailure{code, err}
	}
	stdinTTY := term.IsTerminal(os.Stdin.Fd())
	prompt := strings.Join(args, " ")
	if len(args) == 0 {
		if terminalHungUp(os.Stdin) {
			return errTerminalHangup
		}
		if !stdinTTY {
			const limit = 8 << 20
			data, err := io.ReadAll(io.LimitReader(os.Stdin, limit+1))
			if (err != nil || len(data) == 0) && terminalHungUp(os.Stdin) {
				return errTerminalHangup
			}
			if err != nil {
				return o.inputFailure(1, "PromptInputReadFailed", "failed to read prompt from stdin")
			}
			if len(data) > limit {
				return o.inputFailure(1, "PromptResourceLimitExceeded", "prompt exceeds the local input safety limit")
			}
			prompt = strings.Trim(string(data), " \t\r\n")
		}
		if prompt == "" {
			return o.inputFailure(2, "MissingPrompt", "missing prompt")
		}
	}
	if !utf8.ValidString(prompt) || strings.IndexByte(prompt, 0) >= 0 {
		return o.inputFailure(1, "InvalidPromptText", "prompt must be valid UTF-8 and contain no NUL bytes")
	}
	if o.noSave && o.resume != "" {
		return o.inputFailure(2, "InvalidAskArgs", "--no-save cannot be used with --resume")
	}
	images, err := attachment.LoadImages(".", o.imagePaths)
	if err != nil {
		var load *attachment.LoadError
		if errors.As(err, &load) {
			return o.inputFailure(1, load.Error(), load.Diagnostic())
		}
		return fail(1, err.Error(), err)
	}
	startupFailure := func(label, message string) error {
		if o.json || o.events {
			return o.inputFailure(1, label, message)
		}
		return fail(1, label, errors.New(message))
	}
	if !profile.ValidProviderName(client.Protocol) {
		return startupFailure("InvalidProviderValue", "invalid provider value")
	}
	if !profile.ProviderAvailable(storage, names, client.Protocol) {
		code := 1
		if o.providerFlag {
			code = 2
		}
		return o.inputFailure(code, "UnknownConfiguredProvider", fmt.Sprintf("unknown provider %s; expected chat, gateway, google, codex, grok, copilot, anthropic, or a name under \"providers\" in $GX_HOME/settings.json", printableSetting(o.explicitProvider)))
	}
	cwd, err := canonicalLaunchDirectory()
	if err != nil {
		return fail(1, "WorkspaceError", err)
	}
	startupConnection := client.ConnectionID()
	startupModel, err := profile.Model(storage, startupConnection)
	if err != nil {
		return fail(1, "ConfigError", err)
	}
	if missing := client.MissingModel(storage, cmp.Or(client.Model, startupModel)); missing != nil {
		return o.inputFailure(1, missing.Code, missing.Error())
	}
	if o.missingHome {
		if o.resume != "" {
			return o.inputFailure(1, "HomeNotSet", "home not set")
		}
		if client.Protocol == "gateway" && client.LocalAuth().Source == "unavailable" {
			return o.inputFailure(1, "CredentialStorageUnavailable", "Saved credential storage is unavailable. Check the saved credential, then retry.")
		}
		if !o.noSave {
			return o.inputFailure(1, "HomeNotSet", homeMessage)
		}
	}
	repo := repositoryRoot(cwd)
	w, err := workspace.OpenConfigured(repo, client.AuthPath, storage, cwd, o.directories)
	if err != nil {
		var dirErr *profile.DirectoryError
		if errors.As(err, &dirErr) {
			return o.inputFailure(1, dirErr.Code, dirErr.Message)
		}
		return fail(1, "WorkspaceError", err)
	}
	w.DefaultShellTimeout = o.timeout
	o.overrides.apply(w)
	warnSettings("gx ask:", storage)
	for _, warning := range w.SettingsWarnings {
		fmt.Fprintln(os.Stderr, "gx:", warning)
	}
	maps.Copy(w.Placement, o.placement)
	w.ContextLimits.Apply(o.contextLimits)
	if o.resume == "" {
		if err := o.checkCredentials(client, storage); err != nil {
			return err
		}
	}
	var s *session.Session
	switch {
	case o.noSave:
		s = session.NewEphemeral(cwd)
	case o.resume == "" || o.resumeLast:
		s, err = session.Open(storage, cwd, o.resumeLast)
	default:
		s, err = session.OpenStoredID(storage, cwd, o.resume)
	}
	if err != nil {
		var unsafe *session.LegacyWriteError
		if errors.As(err, &unsafe) {
			message := "the session can't be converted: " + unsafe.Error()
			if o.json {
				fmt.Fprintln(os.Stderr, "gx ask:", message)
			}
			return o.inputFailure(1, "InvalidSessionFormat", message)
		}
		if o.resume != "" {
			switch {
			case errors.Is(err, session.ErrInvalidSessionFormat):
				return fail(1, "InvalidSessionFormat", err)
			case errors.Is(err, session.ErrNoSavedSessions):
				return startupFailure("NoSavedSessions", "no saved sessions")
			case errors.Is(err, session.ErrInvalidSessionID):
				return startupFailure("InvalidArgument", "invalid argument")
			case errors.Is(err, os.ErrNotExist):
				return startupFailure("SessionNotFound", "session not found")
			}
		}
		return fail(1, "SessionError", err)
	}
	defer s.Close()
	defer w.TerminateShellJobs()
	if saved := s.SavedConnection(); provider.ShouldRestoreSessionConnection(saved, o.explicitProvider) {
		client, err = provider.RestoreSessionClient(saved, client, names, newClient)
		if err != nil {
			return o.inputFailure(1, "SessionError", err.Error())
		}
	}
	client.Routing = w.Routing.With(client.Routing)
	runEffort := cmp.Or(effort, o.overrides.effort)
	if fast == nil {
		fast = o.overrides.fast
	}
	if ultra == nil {
		ultra = o.overrides.ultra
	}
	signalCtx, stop := askContext()
	ctx, cancel := context.WithCancelCause(signalCtx)
	defer cancel(nil)
	defer func() { stop(); client.WaitGatewayCheck() }()
	if client.Model == "" {
		// Native chat endpoints have no built-in model to pin on resume.
		if o.explicitProvider == "" || client.Protocol == "chat" && startupModel == "" {
			client.Model = client.SavedModel(s)
		}
		if client.Model == "" {
			client.Model = startupModel
			if client.ConnectionID() != startupConnection {
				client.Model, err = profile.Model(storage, client.ConnectionID())
				if err != nil {
					return fail(1, "ConfigError", err)
				}
			}
		}
	}
	if missing := client.MissingModel(storage, client.Model); missing != nil {
		return o.inputFailure(1, missing.Code, missing.Error())
	}
	if o.resume != "" {
		if err := o.checkCredentials(client, storage); err != nil {
			return err
		}
	}
	if o.resume == "" && w.DefaultEffort != "" {
		if err = s.SetEffort(w.DefaultEffort); err != nil {
			return fail(1, "SessionError", err)
		}
	}
	if client.Model == "" && (client.Protocol == "copilot" || client.Protocol == "anthropic") && client.Connection == nil {
		client.Model = "auto"
	}
	if client.Model == "" && client.Protocol == "google" && client.Connection == nil {
		client.Model = provider.GoogleDefaultModel
	}
	if client.Protocol == "gateway" {
		var paid bool
		if o.resume != "" && client.Model == "" {
			client.Model = provider.GatewayDefaultModel
		}
		client.Model, paid = client.GatewayStartModel(ctx, storage, client.Model, !o.noSave)
		if paid {
			standard := false
			if fast == nil {
				fast = &standard
			}
			if ultra == nil {
				ultra = &standard
			}
		}
	}
	// Seed unbound sessions once. A resumed request can override the provider
	// and model without changing where later requests resume.
	if s.SavedConnection() == "" && (client.Model != "" || client.Connection != nil) {
		savedModel := startupModel
		if savedModel == "" {
			savedModel = client.Model
			if client.Protocol == "gateway" {
				savedModel = provider.GatewayDefaultModel
			}
		}
		if err = s.SetModel(client.SessionConnectionID(), savedModel); err != nil {
			return fail(1, "SessionError", err)
		}
	}
	ultraDefault, err := profile.UltrafastDefault(storage, w.LaunchDirectory)
	if err != nil {
		return fail(1, "ConfigError", err)
	}
	defaultFast, binding, err := profile.FastDefault(storage, cwd, client.ConnectionID())
	if err != nil {
		return fail(1, "ConfigError", err)
	}
	if err = s.InitializeSpeed(defaultFast, binding, ultraDefault); err != nil {
		return fail(1, "SessionError", err)
	}
	client.UltrafastMode = func() bool { return s.UltrafastMode(ultra) }
	if client.UltrafastMode() {
		if err := client.CheckUltrafast(ctx); err != nil {
			return fail(1, "UltrafastUnavailable", err)
		}
	}
	client.FastMode = func() bool { return s.FastMode(fast, defaultFast) }
	s.SetLaunchEffort(runEffort)
	client.ReasoningEffort = s.ReasoningEffort
	if err = s.TrackLive(cmp.Or(s.SavedModel(s.SavedConnection()), client.Model)); err != nil {
		return fail(1, "SessionError", err)
	}
	result.Session = s.ID()
	result.Model = client.Model
	plain := !o.json && !o.events && !o.quiet
	ops := s.Operations()
	opStart := len(ops)
	stdout := askOutput{file: os.Stdout, cancel: cancel}
	var display *askTerminal
	readLine := terminal.NewPromptReader(os.Stdin)
	if plain && term.IsTerminal(os.Stdout.Fd()) {
		display = &askTerminal{out: stdout, session: s}
		display.restoreOutputSources(ops)
		color := !o.noColor && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
		var background *bool
		theme, source := profile.RequestTheme(storage, o.overrides.theme)
		if color && stdinTTY && profile.NamedThemeFollowsBackground(theme) {
			background, readLine, err = terminal.ProbePromptBackground(ctx, os.Stdin, os.Stdout)
			if err != nil {
				return fail(1, "TerminalError", err)
			}
		}
		palette, notice := profile.StartupPalette(storage, theme, source, color, background)
		display.header(client.Model, client.ReasoningEffort(), client.FastMode(), client.UltrafastMode(), color, palette)
		if stdinTTY && notice != "" {
			fmt.Fprintln(display.out, gateway.SafeLine(notice))
		}
		defer func() {
			display.finishLine()
			if runErr == nil && ctx.Err() != nil {
				runErr = context.Cause(ctx)
			}
		}()
	}
	a := agent.Agent{CacheWarming: o.overrides.cacheWarming, SessionTitles: o.overrides.sessionTitles, HookActivation: profile.HookActivation{Override: o.overrides.hooks}, HookSurface: "ask", RetryBudget: 5 * time.Minute, Profile: storage, Session: s, Provider: client, Workspace: w, Mode: mode, SystemPrompt: o.system, Print: func(string) {}}
	var sessionHooks agent.SessionHooks
	defer sessionHooks.End(&a, "exit")
	defer sessionHooks.Close()
	inputGone := func() bool {
		if !terminalHungUp(os.Stdin) {
			return false
		}
		cancel(errors.Join(errTerminalHangup, agent.ErrSessionClosing))
		return true
	}
	readPrompt := func(ctx context.Context) (string, error) {
		if inputGone() {
			return "", errTerminalHangup
		}
		line, err := readLine(ctx)
		if err != nil && inputGone() {
			return "", errTerminalHangup
		}
		return line, err
	}
	a.Confirm = func(ctx context.Context, question agent.ApprovalPrompt) (string, error) {
		if !plain && !o.promptPermissions {
			return "", agent.ErrApprovalUnavailable
		}
		if inputGone() {
			return "", errTerminalHangup
		}
		if !stdinTTY {
			return "", agent.ErrApprovalUnavailable
		}
		if display != nil {
			display.finishLine()
		}
		fmt.Fprint(os.Stderr, question.Text, "\nAllow? [y/N] ")
		sessionHooks.Notification(&a, "permission_prompt", "gx needs your permission to continue")
		line, err := readPrompt(ctx)
		if err == io.EOF {
			err = nil
		}
		return strings.TrimSpace(line), err
	}
	if display != nil && stdinTTY && term.IsTerminal(os.Stderr.Fd()) {
		a.MCP = &mcp.Runtime{Notice: func(s string) { display.finishLine(); fmt.Fprintln(os.Stderr, s) }, Confirm: terminal.LineFormConfirmation(readPrompt, os.Stderr, func() {
			display.finishLine()
			sessionHooks.Notification(&a, "question", "gx has a question for you")
		})}
		defer a.MCP.Close()
	}
	if ms, err := strconv.ParseUint(os.Getenv("GX_TEST_RECOVERY_RETRY_BUDGET_MS"), 10, 32); err == nil && ms >= 100 && ms <= 300000 {
		a.RetryBudget = time.Duration(ms) * time.Millisecond
	}
	if display != nil {
		a.RequestStarted = display.startRequest
		a.AssistantTextDone = display.finishRequest
	}
	a.RetryStatus = func(status model.RetryStatus) {
		if status.State == "" {
			result.Recovery = nil
			return
		}
		result.Recovery = &status
		terminalWarning := status.State == "failed" && strings.HasPrefix(status.Message, "⚠ ")
		if terminalWarning || status.Message != "" && status.State != "failed" && !o.quiet {
			recordNotice("system", "neutral", status.Message)
			if display != nil {
				display.finishLine()
			}
			fmt.Fprintln(os.Stderr, "[notice]", status.Message)
		}
	}

	a.OperationalNotice = func(message string) {
		if !o.quiet {
			if display != nil {
				display.finishLine()
			}
			fmt.Fprintln(os.Stderr, "[notice]", message)
		}
	}
	a.Notice = func(message string) {
		recordNotice("system", "neutral", message)
		a.OperationalNotice(message)
	}
	contextNotices := make(map[string]bool)
	a.ContextNotice = func(message string) {
		if !contextNotices[message] {
			contextNotices[message] = true
			a.Notice(message)
		}
	}
	a.HookNotice = func(level, text string) {
		text = gateway.SafeLine(text)
		tone := "neutral"
		if level == "warning" {
			tone = "warning"
		}
		recordNotice("hooks", tone, text)
		if !o.quiet {
			if display != nil {
				display.finishLine()
			}
			fmt.Fprintln(os.Stderr, "[notice]", text)
		}
	}
	fetchCompletions := map[string]*webfetch.Completion{}
	w.WebEvents.Complete = func(id string, c webfetch.Completion) { fetchCompletions[id] = &c }
	a.SkillDiagnostic = func(message string) { fmt.Fprint(os.Stderr, message) }
	encoder := json.NewEncoder(stdout)
	var writeErr error
	if o.events {
		writeErr = encoder.Encode(map[string]string{"type": "turn_start", "model": client.Model, "provider": client.Protocol, "session_id": s.ID()})
	}
	reportShellNotice := func() {
		if notice := workspace.TakeShellStartupNotice(); notice != "" {
			a.Notice(notice)
		}
	}
	if !o.quiet {
		a.MCPProgress = func(_ string, text string) { fmt.Fprintln(os.Stderr, gateway.SafeLine(text)) }
	}
	events := askToolEvents{active: make(map[string]string), emit: func(event map[string]string) {
		if writeErr == nil {
			writeErr = encoder.Encode(event)
		}
	}}
	if o.events {
		a.UnexecutedTool = func(id, name, reason string) { events.end(id, name, "failed", reason) }
	}
	a.ToolEvent = func(call model.Call, activity, status, result string, edit *session.EditSummary) {
		reportShellNotice()
		var args askToolTargetArgs
		_ = json.Unmarshal([]byte(call.Arguments), &args)
		target := args.Path
		if call.Name == "shell" {
			target = args.Command
		} else if call.Name == "search" {
			target = args.Query
		}
		if display != nil {
			display.tool(call, target, status, result, edit)
		} else if status == "started" && call.Name == "vision" {
			fmt.Fprintln(os.Stderr, askToolLabel(call.Name, target))
		} else if status == "started" && call.Name == "web_search" && activity == "Searching web" {
			fmt.Fprintln(os.Stderr, activity)
		} else if status == "started" {
			fmt.Fprintf(os.Stderr, "[%s] %s\n", printableSetting(call.Name), printableSetting(target))
		}
		if !o.events || writeErr != nil {
			return
		}
		if status == "started" {
			events.start(call.ID, call.Name, args.eventTarget(w, s.ID(), call))
		} else {
			events.end(call.ID, call.Name, status, result)
		}
	}
	var output bytes.Buffer
	a.RestartAnswer = func(discard int) {
		output.Truncate(output.Len() - discard)
		if !o.quiet {
			fmt.Fprintln(os.Stderr, "↻ Restarted the answer")
		}
	}
	a.AssistantText = func(v string) {
		output.WriteString(v)
		if display != nil {
			display.text(v)
		} else if plain {
			fmt.Fprint(stdout, v)
		}
	}
	start := len(s.Messages())
	if writeErr != nil {
		return writeErr
	}
	if !o.noSave {
		a.ChildProvider = childProvider(newClient)
	}
	if o.json || o.events {
		a.ReportChildUsage = result.childUsageReporter()
	}
	err = a.RunWithImages(ctx, prompt, images)
	reportShellNotice()
	if o.events && ctx.Err() == nil {
		for id, name := range events.active {
			events.end(id, name, "cancelled", "")
		}
	}
	if writeErr != nil {
		return writeErr
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	result.Output = output.String()
	messages := s.Messages()[start:]
	for i, m := range messages {
		if m.Role == "assistant" || m.Role == model.SummaryRequestRole || m.Role == model.StopContinuationRole {
			result.ServedModel = m.ServedModel
			if m.ServedBy != "" {
				result.Resolved = &m.ServedBy
			}
		}
		if m.Role == "assistant" || m.Role == "tool" || m.Role == model.SummaryRequestRole || m.Role == model.StopContinuationRole {
			result.Usage.Add(m.Usage)
		}
		if m.Role != "assistant" && m.Role != model.StopContinuationRole {
			continue
		}
		if len(m.Calls) == 0 {
			result.Final = model.JoinedReply(messages, i)
		} else {
			result.Steps++
		}
	}
	for _, op := range s.Operations()[opStart:] {
		record := askToolRecord(op)
		record.WebFetch = fetchCompletions[op.Call.ID]
		result.Calls = append(result.Calls, record)
	}
	if errors.Is(err, agent.ErrPromptBlocked) {
		result.Exit = 1
		if writeErr := o.writeResult(result); writeErr != nil {
			return writeErr
		}
		return errors.Join(errReported, &askFailure{1, err})
	}
	if errors.Is(err, agent.ErrStepLimit) {
		recordNotice("system", "neutral", err.Error())
		return fail(1, "StepLimit", err)
	}
	if errors.Is(err, agent.ErrApprovalUnavailable) {
		return fail(1, "NonInteractivePermissionRequired", err)
	}
	var imageErr model.ImagePromptError
	if errors.As(err, &imageErr) {
		var catalog *model.ImageCatalogFailure
		if errors.As(err, &catalog) {
			fmt.Fprintln(os.Stderr, catalog.Diagnostic)
		}
		result.Exit, result.Error = 1, string(imageErr)
		result.Partial = result.Output != "" && result.Final == ""
		if writeErr := o.writeResult(result); writeErr != nil {
			return writeErr
		}
		if !o.json {
			fmt.Fprintln(os.Stderr, "gx ask:", imageErr.Error())
		}
		return errors.Join(errReported, &askFailure{1, err})
	}
	var coded interface {
		error
		ProviderErrorCode() string
	}
	if errors.As(err, &coded) {
		trace := debugtrace.OpenContext(ctx, storage)
		trace.Line("core", "command error err=%s", coded.ProviderErrorCode())
		trace.Close()
		failure := fail(1, coded.ProviderErrorCode(), coded)
		if o.json || o.events {
			return errors.Join(errReported, failure)
		}
		return failure
	}
	if err != nil {
		return fail(1, "RequestFailed", err)
	}
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	if o.finalReply != nil {
		*o.finalReply = result.Final
	}
	return o.writeResult(result)
}
