package workspace

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unicode/utf8"

	"gx/internal/filelock"
	"gx/internal/mcp"
	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/runner"
	"gx/internal/webfetch"
)

type Workspace struct {
	DefaultShellTimeout   *time.Duration // Used for captured runs that omit timeout_ms.
	SubagentTool          *model.Tool    // Supplied by the host when the session can delegate.
	Monitors              *Monitors
	sandbox               *runner.Config
	sandboxErr            error
	SandboxSetup          *runner.Setup
	WebEvents             webfetch.Events
	WebArtifacts          webfetch.ArtifactStore
	fetchCache            *webfetch.Cache
	ContextNotice         func(string)
	SkillDiagnostic       func(string)
	AllowInstruction      func(path string, info os.FileInfo) (bool, error)
	AttachmentCatalog     func() []model.Image
	InspectImages         func(context.Context, string, []model.Image, int) (model.VisionResult, error)
	AgentTools            profile.NameList
	ToolRules             profile.PermissionRules
	ShellSteering         *ShellSteering
	ShellOwner            string
	NewShellReplay        func() (*os.File, error)
	jobs                  *shellJobs
	directoryGroup        *DirectoryGroup
	directoryVersion      *directorySnapshot
	DirectoryLaunch       profile.DirectoryLaunch
	SavedDirectories      []string
	AdditionalDirectories []string
	DirectoryRows         []profile.DirectoryRow // Last observed availability for read-only listings during a turn.
	MCP                   *mcp.Runtime
	LaunchDirectory       string
	Routing               profile.GatewayRouting
	DefaultEffort         string
	FirstToolChoice       string
	ReviewModel           string
	SettingsWarnings      []string
	Placement             ToolPlacement
	ContextLimits         ContextLimits
	RepositoryRoot        string // Root for repository-scoped settings.
	Root                  string
	OmitInstructions      bool
	startupRulesLoaded    bool
	MaxAgentSteps         uint64
	AutoCompactPercent    uint64
	MaxToolResultBytes    uint64
	skillAuthorities      []string
	hookTrustPath         string
	authPath              string
}

// ChildWorkspace keeps the launch configuration while giving the child its own
// background shell jobs. Job handles belong to the agent that started them.
func (w *Workspace) ChildWorkspace() *Workspace {
	child := *w
	child.Monitors = nil
	child.jobs = new(shellJobs)
	child.fetchCache = new(webfetch.Cache)
	child.WebArtifacts = nil
	child.WebEvents = webfetch.Events{Subagent: true}
	child.MCP = nil
	child.ShellSteering = nil
	return &child
}

func Open(root, authPath string) (*Workspace, error) {
	path, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("%s is not a directory", path)
	}
	authPath, err = filepath.Abs(authPath)
	if err != nil {
		return nil, err
	}
	return &Workspace{fetchCache: new(webfetch.Cache), jobs: new(shellJobs), LaunchDirectory: path, Placement: ToolPlacement{}, Root: path, RepositoryRoot: path, authPath: profilePathSpelling(authPath), hookTrustPath: filepath.Join(filepath.Dir(authPath), profile.HooksTrustFile), AutoCompactPercent: profile.DefaultCompactPercent, MaxToolResultBytes: profile.DefaultToolBytes}, nil
}

// ConfigureSandbox selects the runner policy for this launch and its children.
func (w *Workspace) ConfigureSandbox(enabled bool) {
	w.sandbox, w.sandboxErr = nil, nil
	if !enabled {
		return
	}
	cfg, err := runner.ReadConfig(filepath.Dir(w.hookTrustPath))
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		w.sandboxErr = err
		return
	}
	w.sandbox = &cfg
}

// OpenConfigured applies the profile and project defaults once at session startup.
func OpenConfigured(root, authPath, storage, cwd string, launch profile.DirectoryLaunch) (*Workspace, error) {
	return new(DirectoryGroup).OpenConfigured(root, authPath, storage, cwd, launch)
}

func (g *DirectoryGroup) OpenConfigured(root, authPath, storage, cwd string, launch profile.DirectoryLaunch) (*Workspace, error) {
	w, err := Open(cwd, authPath)
	if err != nil {
		return nil, err
	}
	w.hookTrustPath = filepath.Join(storage, profile.HooksTrustFile)
	w.RepositoryRoot, err = filepath.EvalSymlinks(root)
	if err != nil {
		return nil, err
	}
	primary := w.Root
	enabled, settingErr := profile.ExperimentalEnabled(storage, primary, profile.SandboxExecution)
	if settingErr != nil {
		w.sandboxErr = settingErr
	} else {
		w.ConfigureSandbox(enabled)
	}
	if err := g.attach(w, storage, launch); err != nil {
		return nil, err
	}
	layers, err := profile.SettingsLayers(storage, primary)
	if err != nil {
		return nil, err
	}
	w.ContextLimits, err = loadProfileLimits(layers)
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, layer := range layers {
		if choice := profile.ParseFirstToolChoice(layer.FirstToolChoice); choice != "" {
			w.FirstToolChoice = choice
		}
		if id := layer.Reviewer(); id != "" {
			w.ReviewModel = id
		}
		if layer.Diagnostic != "" {
			w.SettingsWarnings = append(w.SettingsWarnings, layer.Diagnostic)
		}
		if layer.EffortWarning != "" {
			w.SettingsWarnings = append(w.SettingsWarnings, layer.EffortWarning)
		}
		if layer.EffortReset || layer.Effort != "" {
			w.DefaultEffort = layer.Effort
		}
		if layer.Authorities != nil {
			paths = layer.Authorities
		}
	}
	placement, malformed, err := profile.ResolveToolPlacement(storage, primary)
	if err != nil {
		return nil, err
	}
	for range malformed {
		w.SettingsWarnings = append(w.SettingsWarnings, profile.PlacementDiagnostic())
	}
	for name, value := range placement {
		w.Placement[profile.CanonicalToolName(name)] = value == "toolbox"
	}
	if id := profile.ReviewModelID(os.Getenv("GX_REVIEW_MODEL")); id != "" {
		w.ReviewModel = id
	}
	paths = append(paths, filepath.SplitList(os.Getenv("GX_SKILL_SYMLINK_AUTHORITIES"))...)
	for _, path := range paths {
		path = strings.TrimSpace(path)
		if !profile.ValidAuthority(path) {
			continue
		}
		if canonical, err := filepath.EvalSymlinks(path); err == nil {
			path = canonical
		}
		w.skillAuthorities = append(w.skillAuthorities, filepath.Clean(path))
	}
	settings, _, err := profile.ProjectSettings(cwd)
	if err != nil {
		return nil, err
	}
	projectRouting := profile.RoutingSettings{ProviderOrder: settings["provider_order"], ProviderStrict: settings["provider_strict"]}
	w.Routing = projectRouting.Effective()
	for _, layer := range layers {
		w.Routing = w.Routing.With(layer.Routing)
	}
	w.Routing = w.Routing.With(profile.RoutingEnvironment())
	entries, err := profile.AgentSettingEntries(storage, primary, "", true)
	if err != nil {
		return nil, err
	}
	if settings == nil || !profile.ValidProjectAgentSettings(settings) {
		settings = map[string]json.RawMessage{}
	}
	// The compaction threshold can only come from the profile or environment.
	delete(settings, profile.CompactSetting)
	for _, e := range entries {
		if e.Valid {
			settings[e.Key] = e.Raw
		}
	}
	w.OmitInstructions = string(settings["context"]) == "false"
	for _, key := range []string{profile.StepSetting, profile.ToolBytesSetting, profile.CompactSetting} {
		n, set := profile.ParseLimit(key, string(settings[key]))
		if name := profile.LimitEnv(key); name != "" {
			if override, ok := profile.ParseLimit(key, strings.TrimSpace(os.Getenv(name))); ok {
				n, set = override, true
			}
		}
		if !set {
			continue
		}
		switch key {
		case profile.StepSetting:
			w.MaxAgentSteps = n
		case profile.CompactSetting:
			w.AutoCompactPercent = n
		case profile.ToolBytesSetting:
			w.MaxToolResultBytes = n
		}
	}
	return w, nil
}

// resolve canonicalizes the existing ancestor of a proposed new file as well.
func (w *Workspace) resolve(raw string) (string, error) {
	path := filepath.FromSlash(raw)
	if path == "~" || strings.HasPrefix(path, "~"+string(filepath.Separator)) {
		home, err := os.UserHomeDir()
		if err != nil || !filepath.IsAbs(home) {
			return "", errors.New("cannot expand ~ without an absolute home directory")
		}
		path = home + strings.TrimPrefix(path, "~")
	}
	base := w.Root
	volume := filepath.VolumeName(path)
	if filepath.IsAbs(path) {
		base = volume + string(filepath.Separator)
		path = strings.TrimPrefix(path, volume)
	} else if volume != "" {
		return "", fmt.Errorf("drive-relative path is ambiguous: %s", path)
	}
	// Resolve each symlink before interpreting a subsequent "..". Cleaning
	// first could turn an external target into an apparently local one.
	for _, part := range strings.Split(path, string(filepath.Separator)) {
		switch part {
		case "", ".":
			continue
		case "..":
			base = filepath.Dir(base)
			continue
		}
		base = filepath.Join(base, part)
		info, err := os.Lstat(base)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", err
		}
		// On Windows even an ordinary component may use an 8.3 alias.
		if runtime.GOOS == "windows" || info.Mode()&os.ModeSymlink != 0 {
			base, err = filepath.EvalSymlinks(base)
			if err != nil {
				return "", err
			}
		}
	}
	return base, nil
}

// DisplayPath shortens absolute file targets for tool events. Preserve the
// supplied spelling inside the workspace, including paths through symlinks.
func (w *Workspace) DisplayPath(path string) string {
	if !filepath.IsAbs(path) || filepath.Dir(w.Root) == w.Root {
		return path
	}
	root := filepath.ToSlash(w.Root)
	slashPath := filepath.ToSlash(path)
	if slashPath == root {
		return "."
	}
	if suffix, ok := strings.CutPrefix(slashPath, root+"/"); ok {
		if suffix = strings.TrimLeft(suffix, "/"); suffix != "" {
			return suffix
		}
		return "."
	}
	// The supplied path may enter through an alias outside the workspace.
	// resolve also follows aliases above a file that has yet to be written.
	if resolved, err := w.resolve(path); err == nil {
		if rel, inside := w.relative(resolved); inside {
			return rel
		}
	}
	return path
}

func (w *Workspace) relative(path string) (string, bool) {
	return relativeTo(w.Root, path)
}

func relativeTo(root, path string) (string, bool) {
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return path, false
	}
	return filepath.ToSlash(rel), true
}

// containingRoot keeps the primary directory's relative paths stable. Files
// in an additional directory retain absolute paths in diffs and tool results.
func (w *Workspace) containingRoot(path string) string {
	if _, inside := w.relative(path); inside {
		return w.Root
	}
	for _, dir := range w.AdditionalDirectories {
		if _, inside := relativeTo(dir, path); inside {
			return dir
		}
	}
	return ""
}

const maxFileBytes = 4 << 20
const maxMutationFileBytes = 16 << 20

func (w *Workspace) openTextFile(path string) (*os.File, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is %w", path, errNotRegular)
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}

	credential, err := w.credential()
	if err != nil {
		f.Close()
		return nil, err
	}
	opened, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if !opened.Mode().IsRegular() {
		f.Close()
		return nil, fmt.Errorf("%s is %w", path, errNotRegular)
	}
	if credential.matches(path, opened) {
		f.Close()
		return nil, errPrivateFile
	}
	return f, nil
}
func (w *Workspace) readText(path string) (string, error) {
	f, err := w.openTextFile(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return readTextFrom(f, path)
}

func readTextFrom(f io.Reader, path string) (string, error) {
	b, err := io.ReadAll(io.LimitReader(f, maxMutationFileBytes+1))
	if err != nil {
		return "", err
	}
	if len(b) > maxMutationFileBytes {
		return "", errors.New("file mutation preparation failed: the file is larger than the 16 MiB limit for edit_file and write_file; make the change with a shell command instead")
	}
	s := string(b)
	if !utf8.ValidString(s) || strings.IndexByte(s, 0) >= 0 {
		return "", fmt.Errorf("%s contains binary data", path)
	}
	return s, nil
}

// Instructions returns the root and nested AGENTS.md files in precedence order.
func (w *Workspace) Instructions(path string) (string, error) {
	return w.instructions(path, nil)
}

func (w *Workspace) instructions(path string, scoped *[]ScopedRule) (string, error) {
	if w.OmitInstructions {
		return "", nil
	}
	target, err := w.resolve(path)
	if err != nil {
		return "", err
	}
	if _, inside := w.relative(target); !inside {
		return "", nil
	}
	info, err := os.Stat(target)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return "", err
	}
	if info == nil || !info.IsDir() {
		target = filepath.Dir(target)
	}
	relative, inside := w.relative(target)
	if !inside {
		return "", fmt.Errorf("workspace root is unavailable: %s", w.Root)
	}
	dirs := []string{w.Root}
	if relative != "." {
		for _, part := range strings.Split(relative, "/") {
			dirs = append(dirs, filepath.Join(dirs[len(dirs)-1], part))
		}
	}
	if scoped != nil && w.startupRulesLoaded {
		dirs = dirs[1:]
	}
	var omissions ruleOmissions
	text, markers, err := w.collectInstructionBlocks(dirs, scoped, false, &omissions)
	markers = strings.TrimSpace(markers + "\n\n" + strings.Join(omissions.render(w.ContextNotice), "\n\n"))
	if scoped != nil && len(*scoped) > 0 && markers != "" {
		last := &(*scoped)[len(*scoped)-1]
		last.Content += "\n\n" + markers
	}
	return strings.TrimSpace(text + "\n\n" + markers), err
}

type Action struct {
	QuestionArgs             map[string]any
	ResultRead               *ResultSelector
	monitor                  *monitorInput
	placementNotice          string
	providerLaunch           *runner.Launch
	fetchURL                 *webfetch.Target
	CommandFailed            bool
	CommandResult            *model.CommandResult
	mutationEntries          []mutationEntry
	VisionResult             *model.VisionResult
	Usage                    *model.Usage
	find                     *findInput
	vision                   *visionRequestAction
	ReadImage                *model.Image
	MCPImages                []model.Image
	FullFileView             bool
	lines                    readRange
	shell                    ShellRun
	shellEpoch               uint64
	implicitProfile          bool
	mcpSchema                string
	mcpRun                   bool
	mcpIdentity, mcpOriginal string
	mcpOpen                  string
	definition               string
	lookup                   *toolboxSearch
	install                  *skillSource
	skill                    *skillRead
	Call                     model.Call
	Edit                     *model.Edit
	ScopedRules              []ScopedRule
	Instructions             string
	Routine                  bool
	// Target is the canonical path or shell working directory shown to the reviewer.
	Target    string
	workspace *Workspace
	rawPath   string
	args      map[string]string
	direct    []string
}

// ExternalMutationIdentity identifies the requested change even when a repeat
// names a different alias for the same external target.
func (a *Action) ExternalMutationIdentity() ([sha256.Size]byte, bool) {
	var key [sha256.Size]byte
	if a.Edit == nil || a.workspace.containingRoot(a.Target) != "" {
		return key, false
	}
	h := sha256.New()
	// Resolved paths and the validated mutation fields contain no NUL bytes.
	first, second := a.args["content"], ""
	if a.Call.Name == "edit_file" {
		first, second = a.args["old_string"], a.args["new_string"]
	}
	for _, field := range []string{a.Call.Name, a.Target, first, second} {
		io.WriteString(h, field)
		io.WriteString(h, "\x00")
	}
	h.Sum(key[:0])
	return key, true
}

// PermissionTool names the operation covered by a saved tool rule.
func (a *Action) PermissionTool() string {
	if a.Call.Name == "monitor" || a.shell.SessionID != "" {
		return "terminal"
	}
	if a.skill != nil {
		return "skill"
	}
	return a.Call.Name
}

// SkillPermissionTarget is the discovered skill name on open, or the submitted
// source and optional skill selector on install. Execution keeps its resolved path.
func (a *Action) SkillPermissionTarget() (string, bool) {
	if a.skill != nil {
		return a.skill.skill.Name, true
	}
	if a.install != nil && a.Call.Name == "install_skill" {
		source := a.args["source"]
		if selector, ok := a.args["skill"]; ok {
			source += "#" + selector
		}
		return source, true
	}
	return "", false
}

// ReadRuleTarget returns the path fx matches for file inspection permissions.
func (w *Workspace) ReadRuleTarget(a *Action) (string, bool) {
	switch a.Call.Name {
	case "read_file", "glob_files", "list_files", "grep_files", "search":
		target, _ := w.relative(a.Target)
		return target, true
	default:
		return "", false
	}
}

func (a *Action) ExecuteMCPCommand(ctx context.Context) (string, error) {
	if !a.mcpRun {
		return "", errors.New("not an MCP action")
	}
	gate := &a.workspace.ShellSteering.review
	gate.Unlock()
	err := reserveMCPCall(ctx)
	gate.Lock()
	if err != nil {
		return "", err
	}
	defer func() { <-mcpCallSlots }()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return a.workspace.MCP.RunCommand(ctx, a.Call.Name, a.Call.Arguments, a.mcpSchema, gate)
}

func (a *Action) MCPPermissionIdentity() (string, string) { return a.mcpIdentity, a.mcpOriginal }

func (a *Action) IsMCPCall() bool { return a.mcpRun }

func (a *Action) CanRemember() bool {
	return !a.shell.Reload && (!a.mcpRun || a.workspace.MCP.KnownTool(a.Call.Name))
}

// ReviewSchema returns the discovered schema of a dynamic tool without
// connecting to or executing the server during permission review.
func (a *Action) ReviewSchema() (string, bool) {
	if !a.mcpRun {
		return "", false
	}
	return a.workspace.MCP.ReviewSchema(a.Call.Name), true
}

func (a *Action) ShellCommand() string {
	if a.shell.SessionID != "" {
		if a.shell.Chars != "" {
			return fmt.Sprintf("send %q to %s", a.shell.Chars, a.shell.SessionID)
		}
		return a.shell.Action + " " + a.shell.SessionID
	}
	return a.args["command"]
}

func (w *Workspace) Prepare(ctx context.Context, call model.Call) (*Action, error) {
	return w.PrepareWithSkills(ctx, call, nil)
}

func (w *Workspace) PrepareWithSkills(ctx context.Context, call model.Call, catalog []Skill) (*Action, error) {
	return w.prepare(ctx, call, catalog, w.DefaultShellTimeout)
}

func (w *Workspace) prepare(ctx context.Context, call model.Call, catalog []Skill, shellTimeout *time.Duration) (*Action, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if w.MCP != nil && strings.HasPrefix(call.Name, "mcp_") {
		target, err := w.MCP.Target(call.Name)
		if err != nil {
			return nil, err
		}
		args, schema, err := w.MCP.PrepareArguments(call.Name, call.Arguments)
		if err != nil {
			return nil, err
		}
		original := call.Arguments
		call.Arguments = args
		return &Action{Call: call, workspace: w, Target: target, mcpRun: true, mcpSchema: schema, mcpIdentity: w.MCP.PermissionIdentity(call.Name), mcpOriginal: original}, nil
	}
	if call.Name == "monitor" {
		return w.prepareMonitor(ctx, call)
	}
	if call.Name == "web_search" {
		if err := validateSearchArguments(call.Arguments); err != nil {
			return nil, err
		}
		return nil, errors.New("web_search is unavailable: no local runtime with a configured Gateway transport policy is installed")
	}
	if call.Name == "ask_user_question" {
		var args map[string]any
		if err := json.Unmarshal([]byte(call.Arguments), &args); err != nil {
			return nil, errors.New("expected an object for ask_user_question")
		}
		if _, legacy := args["permission_request_id"]; legacy {
			return nil, errors.New("(ask_user_question: permission_request_id is no longer supported; use the safety review advice to choose a different action)")
		}
		return &Action{Call: call, workspace: w, QuestionArgs: args, Target: call.Name, Routine: true}, nil
	}
	if call.Name == "read_tool_result" {
		req, err := ParseResultSelector(call)
		if err != nil {
			return nil, err
		}
		return &Action{Call: call, workspace: w, ResultRead: req, Target: call.Name, Routine: true}, nil
	}
	if call.Name == "web_fetch" {
		u, err := webfetch.ParseArguments(call.Arguments)
		if err != nil {
			return nil, err
		}
		return &Action{Call: call, workspace: w, Target: u.Domain(), fetchURL: u}, nil
	}
	if call.Name == "vision" {
		return w.prepareVision(call)
	}
	if call.Name == "toolbox" {
		return w.prepareToolbox(call, catalog)
	}
	if call.Name == "skill" {
		return w.prepareSkill(call, catalog)
	}
	var args map[string]string
	var lines readRange
	var find *findInput
	var run ShellRun
	if call.Name == "shell" {
		var err error
		run, err = ParseShellRun(call.Arguments)
		if err != nil {
			return nil, err
		}
		if run.Runner != "" && w.sandbox == nil && w.sandboxErr == nil {
			return nil, shellProblem("Field \"runner\" is not accepted for run.", nil)
		}
		if run.Action == "run" && !run.TTY && run.Timeout == 0 && shellTimeout != nil {
			run.Timeout = *shellTimeout
		}
		args = map[string]string{"command": run.Command, "cwd": run.Cwd}
		if run.Action != "run" {
			job := w.jobs.get(run.SessionID)
			if job == nil || job.tty && job.owner != w.ShellOwner {
				return nil, &UnknownShellSession{ID: run.SessionID}
			}
			return &Action{Call: call, Target: job.target, workspace: w, shell: run, Routine: run.Action == "interact" && run.Chars == ""}, nil
		}
	} else if call.Name == "read_file" {
		var path string
		var err error
		path, lines, err = parseRead(call.Arguments)
		if err != nil {
			return nil, err
		}
		args = map[string]string{"path": path}
	} else if call.Name == "glob_files" || call.Name == "grep_files" {
		var err error
		find, err = parseFind(call)
		if err != nil {
			return nil, err
		}
		args = map[string]string{"path": find.Path}
	} else {
		var err error
		args, err = arguments(call)
		if err != nil {
			return nil, err
		}
	}
	if call.Name == "install_skill" {
		raw := args["source"]
		install, err := w.prepareInstall(raw, args["skill"], w.Root)
		if err != nil {
			return nil, err
		}
		return &Action{Call: call, Target: install.target, install: install, workspace: w, args: args}, nil
	}
	raw := args["path"]
	if call.Name == "shell" {
		raw = args["cwd"]
	}
	target, err := w.resolveToolTarget(call.Name, raw)
	if err != nil {
		return nil, fileFailure(call.Name, raw, err)
	}
	if call.Name != "shell" {
		if err := w.checkFile(target); err != nil {
			return nil, fileFailure(call.Name, target, err)
		}
	}
	var scoped []ScopedRule
	ins, err := w.instructions(target, &scoped)
	if err != nil {
		var pe *os.PathError
		if errors.Is(err, os.ErrPermission) && errors.As(err, &pe) {
			return nil, fileFailure(call.Name, pe.Path, err)
		}
		return nil, err
	}
	a := &Action{Call: call, Target: target, workspace: w, rawPath: raw, find: find, lines: lines, args: args, Instructions: ins, ScopedRules: scoped, shell: run}
	rel, _ := w.relative(target)
	inside := w.containingRoot(target) != ""
	switch call.Name {
	case "shell":
		info, err := os.Stat(target)
		if err != nil {
			return nil, err
		}
		if !info.IsDir() {
			return nil, fmt.Errorf("shell cwd must be a directory: %s", target)
		}
		if w.sandboxErr != nil {
			return nil, fmt.Errorf("gx could not read the sandbox configuration: %w", w.sandboxErr)
		}
		if w.sandbox != nil {
			placement, notice := w.sandbox.Placement(w.Root, run.Command, run.Runner)
			a.placementNotice = notice
			if placement != "local" {
				switch {
				case run.ShellPath != "":
					return nil, errors.New("shell applies only to local runs")
				case run.Reload:
					return nil, errors.New("reload applies only to local runs")
				case run.Profile == "user":
					return nil, errors.New("profile applies only to local runs")
				}
				if run.TTY {
					return nil, errors.New("gx did not run this command: a tty=true command cannot run in a sandbox. Run it without tty, or change the rule in ~/.gx/sandbox/config.json.")
				}
				if _, insideRoot := w.relative(target); !insideRoot {
					return nil, fmt.Errorf("gx did not run this command: a remote run needs a cwd inside the workspace %s.", w.Root)
				}
				a.providerLaunch, err = w.sandbox.Launch(ctx, w.SandboxSetup, filepath.Dir(w.hookTrustPath), w.Root, target, placement, run.Command, run.Timeout)
				if err != nil {
					return nil, err
				}
				return a, nil
			}
		}
		if run.TTY && !supportsShellTTY {
			return nil, shellProblem("Interactive shell terminals are unavailable on this platform.", nil)
		}
		if skillInstallCommand(args["command"]) {
			if run.TTY || run.Profile != "" || run.Reload {
				return nil, shellProblem("Skill installation requires an ordinary captured shell command.", nil)
			}
			a.install, err = w.prepareInstall(args["command"], "", target)
			return a, err
		}
		if (supportsShellProfiles || run.Reload) && a.shell.Profile == "" {
			a.implicitProfile = !run.Reload
			a.shell.Profile = "user"
		}
		if a.shell.Profile != "" {
			if !supportsShellProfiles {
				return nil, shellProblem("Shell profiles require a supported Unix host.", nil)
			}
			if a.shell.ShellPath == "" {
				a.shell.ShellPath, err = loginShell(ctx)
				if err != nil {
					return nil, err
				}
			}
		}
		var snapshotShell string
		if a.shell.Profile == "user" && !run.TTY {
			snapshotShell = a.shell.ShellPath
		}
		a.shellEpoch = startupCache.revision(snapshotShell)
		if run.TTY || run.Profile != "" || run.Reload || startupCache.needsReview(snapshotShell, run.Command) {
			break
		}
		a.direct = directCommand(args["command"], target)
		if len(a.direct) > 0 && a.direct[0] == "/usr/bin/git" && !simpleGit(ctx, target) {
			a.direct = nil
		}
		a.Routine = inside && len(a.direct) > 0
	case "write_file", "edit_file":
		protected, e := w.resolve(w.hookTrustPath)
		if e != nil {
			return nil, e
		}
		if rel, e := filepath.Rel(protected, target); e == nil && rel == "." {
			return nil, errors.New("the hooks trust file changes only through gx hook trust")
		}
		if err := a.prepareMutationEntries(); err != nil {
			return nil, err
		}
		if a.MutationRuleDecision(w.ToolRules, nil) == "deny" {
			return nil, ErrMutationPolicyDenied
		}
		created := !a.mutationEntries[0].present
		var before string
		if !created || call.Name == "edit_file" {
			f, err := w.openTextFile(target)
			if err != nil {
				return nil, err
			}
			defer f.Close()
			info, err := f.Stat()
			if err != nil {
				return nil, err
			}
			id, err := mutationIdentity(target, info)
			if err != nil {
				return nil, err
			}
			if id != a.mutationEntries[0].id {
				return nil, errMutationChanged
			}
			before, err = readTextFrom(f, target)
			if err != nil {
				return nil, err
			}
		}
		after := args["content"]
		if call.Name == "edit_file" {
			old, replacement := args["old_string"], args["new_string"]
			if old == replacement {
				return nil, &EditMatchFailure{identical: true}
			}
			if old == "" {
				return nil, &EditMatchFailure{}
			}
			count := strings.Count(before, old)
			if count == 0 {
				if shown := model.UnescapeCarriedTags(old); shown != old {
					if matches := strings.Count(before, shown); matches > 0 {
						old, replacement = shown, model.UnescapeCarriedTags(replacement)
						count = matches
					}
				}
			}
			if count != 1 {
				return nil, &EditMatchFailure{Path: rel, Target: target, InWorkspace: inside, content: before, old: old, count: count}
			}
			if len(before)-len(old)+len(replacement) > maxMutationFileBytes {
				return nil, errors.New("edit_file failed: the edit would make the file larger than the 16 MiB limit for edit_file; make the change with a shell command instead")
			}
			after = strings.Replace(before, old, replacement, 1)
		}
		if strings.IndexByte(after, 0) >= 0 {
			return nil, errors.New("result must contain no NUL bytes")
		}
		a.Edit = &model.Edit{Path: rel, Before: before, After: after, Created: created}
		for _, name := range []string{profile.SettingsFile, profile.CompactSetting, profile.CompactSetting + ".lock", profile.ToolBytesSetting, profile.ToolBytesSetting + ".lock", profile.StepSetting, profile.StepSetting + ".lock", profile.ModelsFile, profile.ModelsFile + ".lock", profile.FastSetting, profile.FastSetting + ".lock", profile.ContextSetting, profile.ContextSetting + ".lock", profile.HistorySetting, profile.HistorySetting + ".lock", profile.ModeFile, profile.RulesFile, profile.RulesFile + ".lock"} {
			protected, err := w.resolve(filepath.Join(filepath.Dir(w.authPath), name))
			if err != nil {
				return nil, err
			}
			if rel, err := filepath.Rel(protected, target); err == nil && rel == "." {
				return nil, errors.New("use /permissions or /allowlist to change gx permissions")
			}
		}
		a.Routine = (inside || created) && !sensitive(target)
	default:
		a.Routine = true
	}
	return a, nil
}

func sensitive(path string) bool {
	path = "/" + strings.ToLower(filepath.ToSlash(path)) + "/"
	for _, part := range []string{".git/hooks", ".git/config", ".git/config.worktree", ".ssh/authorized_keys", ".ssh/config", "library/launchagents", "library/launchdaemons", ".config/autostart", ".config/fish/config.fish", ".zshrc", ".bashrc", ".bash_profile", ".profile"} {
		if strings.Contains(path, "/"+part+"/") {
			return true
		}
	}
	return false
}

func (a *Action) checkTarget() error {
	target, err := a.workspace.resolveToolTarget(a.Call.Name, a.rawPath)
	if err != nil {
		return err
	}
	if a.Call.Name != "shell" {
		if err := a.workspace.checkFile(target); err != nil {
			return err
		}
	}
	if target != a.Target {
		return errors.New("target changed after preview; request a new action")
	}
	return nil
}
func (a *Action) Execute(ctx context.Context) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if a.monitor != nil {
		return a.executeMonitor(ctx)
	}
	if a.fetchURL != nil {
		return a.workspace.fetchCache.Run(ctx, a.fetchURL, a.workspace.WebArtifacts, a.workspace.WebEvents, a.Call.ID)
	}
	if a.vision != nil {
		return a.inspectVision(ctx)
	}
	if a.mcpRun {
		text, images, err := a.workspace.MCP.RunPreparedMedia(ctx, a.Call.Name, a.Call.Arguments, a.mcpSchema)
		a.MCPImages = images
		return text, err
	}
	if a.mcpOpen != "" {
		return a.workspace.MCP.Open(a.mcpOpen)
	}
	if a.definition != "" {
		return a.definition, nil
	}
	if a.lookup != nil {
		return a.lookup.output(a.workspace)
	}
	if a.install != nil && a.Call.Name == "install_skill" {
		return a.install.install(ctx, a.workspace)
	}
	if a.shell.SessionID != "" {
		return a.workspace.jobs.control(ctx, a)
	}
	if err := a.checkTarget(); err != nil {
		return "", fileFailure(a.Call.Name, a.Target, err)
	}
	switch a.Call.Name {
	case "write_file", "edit_file":
		if err := a.apply(ctx); err != nil {
			return "", err
		}
		if a.Edit.Unchanged() {
			return "No changes to " + a.Edit.Path + "; it already contains the requested content", nil
		}
		return "edited " + a.Edit.Path, nil
	case "skill", "toolbox":
		return a.loadSkill(a.workspace.MaxToolResultBytes)
	case "read_file":
		body, err := a.readFile()
		return body, fileFailure(a.Call.Name, a.Target, err)
	case "glob_files", "grep_files":
		body, err := a.findFiles(ctx)
		return body, fileFailure(a.Call.Name, a.Target, err)
	case "search", "list_files":
		return a.discover(ctx)
	case "shell":
		if a.install == nil {
			return a.workspace.jobs.start(ctx, a)
		}
		if a.shell.Timeout > 0 {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, a.shell.Timeout)
			defer cancel()
		}
		return a.install.install(ctx, a.workspace)
	}
	return "", fmt.Errorf("unknown tool %q", a.Call.Name)
}

// ErrEditDurability means the change was published, but gx could not confirm
// that its directory entry would survive a crash.
var ErrEditDurability = errors.New("edit published but durability is uncertain")

func (a *Action) apply(ctx context.Context) error {
	lock, err := filelock.ForPath(ctx, a.Target)
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := a.checkTarget(); err != nil {
		return err
	}
	dir := filepath.Dir(a.Target)
	entries, err := prepareEditDirectories(a.mutationEntries)
	if err != nil {
		return err
	}
	var info os.FileInfo
	if !a.Edit.Created {
		info, err = os.Stat(a.Target)
		if err != nil {
			return err
		}
	}
	noop := a.Edit.Unchanged()
	var tmp string
	if !noop {
		tmp, err = stageFileEdit(dir, a.Edit.After, info)
		if err != nil {
			return err
		}
		defer os.Remove(tmp)
	}
	if err := a.checkTarget(); err != nil {
		return err
	}
	if !a.Edit.Created {
		before, err := a.workspace.readText(a.Target)
		if err != nil {
			return err
		}
		if before != a.Edit.Before {
			return errMutationChanged
		}
	}
	if err := checkMutationEntries(entries); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if noop {
		return nil
	}
	if a.Edit.Created {
		// A hard link publishes the complete file only if the destination remains absent.
		if err := os.Link(tmp, a.Target); err != nil {
			return err
		}
		if err := os.Remove(tmp); err != nil {
			return fmt.Errorf("%w: %v", ErrEditDurability, err)
		}
	} else if err := os.Rename(tmp, a.Target); err != nil {
		return err
	}
	if err := filelock.SyncDir(dir); err != nil {
		return fmt.Errorf("%w: %v", ErrEditDurability, err)
	}
	return nil
}

func (w *Workspace) RefreshDirectories() ([]profile.DirectoryRow, error) {
	if g := w.directoryGroup; g != nil {
		g.mu.Lock()
		defer g.mu.Unlock()
		w.SyncDirectories()
	}
	rows, err := w.DirectoryLaunch.Rows(w.SavedDirectories)
	if err != nil {
		return nil, err
	}
	w.InstallDirectoryRows(rows)
	if w.directoryGroup != nil {
		w.publishDirectories(w.directoryVersion.storage)
	}
	return rows, nil
}

// InstallDirectoryRows publishes a validated listing and its active roots together.
func (w *Workspace) InstallDirectoryRows(rows []profile.DirectoryRow) {
	var active []string
	for _, row := range rows {
		if row.Active {
			active = append(active, row.Path)
		}
	}
	w.AdditionalDirectories = active
	w.DirectoryRows = rows
}
