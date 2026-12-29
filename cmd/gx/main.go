package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/charmbracelet/x/term"

	"gx/internal/acp"
	"gx/internal/agent"
	"gx/internal/debugtrace"
	"gx/internal/filelock"
	"gx/internal/gateway"
	"gx/internal/mcp"
	"gx/internal/model"
	"gx/internal/netproxy"
	"gx/internal/profile"
	"gx/internal/provider"
	"gx/internal/replay"
	"gx/internal/runner"
	"gx/internal/session"
	"gx/internal/slack"
	"gx/internal/terminal"
	"gx/internal/upgrade"
	"gx/internal/workspace"
)

func defaultProvider(baseURL string) string {
	if baseURL != "" || os.Getenv("GX_API_KEY") != "" || os.Getenv("OPENAI_API_KEY") != "" {
		return "chat"
	}
	return "gateway"
}

func env(key, fallback string) string {
	if value := os.Getenv(key); value != "" {
		return value
	}
	return fallback
}

// repositoryRoot locates the Git worktree, including linked
// worktrees whose .git entry is a file. Plain directories remain valid workspaces.
func repositoryRoot(start string) string {
	for dir := start; ; dir = filepath.Dir(dir) {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			return dir
		}
		if filepath.Dir(dir) == dir {
			return start
		}
	}
}

func permissionModeEnvironment() (string, string) {
	if v := os.Getenv("GX_MODE"); v != "" {
		return v, "GX_MODE"
	}
	v := os.Getenv("GX_PERMISSION_MODE")
	if parsed := profile.CanonicalPermissionMode(v); parsed != "" {
		v = parsed
	}
	return v, "GX_PERMISSION_MODE"
}

// Release builders can set the channel with -ldflags "-X main.buildChannel=dev".
var buildChannel = "stable"

func buildVersion() string {
	if releaseVersion != "" {
		return releaseVersion
	}
	if build, ok := debug.ReadBuildInfo(); ok && build.Main.Version != "" {
		return build.Main.Version
	}
	return "(devel)"
}

func launchUltrafast(override *bool) (*bool, error) {
	raw, ok := os.LookupEnv("GX_ULTRAFAST")
	if !ok {
		return override, nil
	}
	var enabled bool
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "1", "on", "yes", "true":
		enabled = true
	case "0", "off", "no", "false":
	default:
		return override, errors.New("GX_ULTRAFAST must be a boolean")
	}
	if override != nil {
		return override, nil
	}
	return &enabled, nil
}

// Prepare the enclosing directory. Commands create the profile on first use.
func prepareProfileHome(path string) error {
	if path == "" {
		return nil
	}
	if !filepath.IsAbs(path) {
		return errors.New("GX_HOME must be an absolute path")
	}
	path = filepath.Clean(path)
	if filepath.Dir(path) == path {
		return errors.New("GX_HOME can't be the root folder")
	}
	if home, err := os.UserHomeDir(); err == nil && path == filepath.Clean(home) {
		return errors.New("GX_HOME can't be your home folder; gx keeps its folder private")
	}
	for dir := path; ; dir = filepath.Dir(dir) {
		info, err := os.Stat(dir)
		// Windows also uses ENOTDIR for a missing parent. Inspect its
		// ancestors until the first existing entry identifies which case it is.
		if err == nil && !info.IsDir() || errors.Is(err, syscall.ENOTDIR) && !errors.Is(err, os.ErrNotExist) {
			return errors.New("GX_HOME must name a folder, but it or a folder above it is a file")
		}
		if !errors.Is(err, os.ErrNotExist) || filepath.Dir(dir) == dir {
			break
		}
	}
	// Like fx, leave other filesystem errors to the command that uses the profile.
	_ = os.MkdirAll(filepath.Dir(path), 0700)
	return nil
}

// An empty path would let profile readers resolve settings.json, sessions,
// and credential paths against a potentially untrusted working directory.
func temporaryProfile() (string, func(), error) {
	dir, err := os.MkdirTemp("", "gx-profile-")
	if err != nil {
		return "", nil, err
	}
	return filepath.Join(dir, "profile"), func() { os.RemoveAll(dir) }, nil
}

func printCommandHelp(text string) error {
	_, err := fmt.Fprintln(os.Stdout, text)
	return err
}

func stdoutWriteFailure(err error) *os.PathError {
	var write *os.PathError
	if errors.As(err, &write) && write.Op == "write" && write.Path == os.Stdout.Name() {
		return write
	}
	return nil
}

func run() error {
	// Only CLI startup owns the process transport. Leave injected transports
	// and the address-pinned web fetcher alone.
	proxies, proxyWarning := netproxy.Read(os.Getenv)
	if base, ok := http.DefaultTransport.(*http.Transport); ok {
		transport := base.Clone()
		transport.Proxy = proxies.Proxy
		http.DefaultTransport = transport
	}
	resumeToken := os.Getenv("OSC7577_TOKEN")
	programResume := terminal.TakeProgramResume()
	if programResume == nil {
		resumeToken = ""
	}
	if len(os.Args) == 3 && os.Args[1] == "--gx-internal-mcp-owner" {
		return mcp.ServeOwner(os.Args[2])
	}
	storage := os.Getenv("GX_HOME")
	if err := prepareProfileHome(storage); err != nil {
		return err
	}
	if storage == "" {
		if config, err := os.UserConfigDir(); err == nil && filepath.IsAbs(config) {
			storage = filepath.Join(config, "gx")
		}
	}
	catalog := commandCatalog{mods: storage != "" && profile.ModsEnabled(storage)}
	cli := flag.NewFlagSet("gx", flag.ContinueOnError)
	envProvider := os.Getenv("GX_PROVIDER")
	if strings.Trim(envProvider, " \t\r\n") == "" {
		envProvider = ""
	}
	protocol := cli.String("provider", envProvider, "chat, codex, gateway, google, grok, copilot, anthropic, or a configured connection name")
	var route profile.GatewayRouting
	cli.Func("provider-order", "preferred Gateway providers, comma-separated", func(raw string) error {
		order, err := profile.ParseProviderOrder(raw)
		if err == nil {
			route.Order = order
		}
		return err
	})
	for _, flagName := range []string{"provider-strict", "no-provider-strict"} {
		cli.BoolFunc(flagName, "restrict or relax Gateway routing for this launch", func(raw string) error {
			value, err := strconv.ParseBool(raw)
			if err == nil {
				if flagName == "no-provider-strict" {
					value = !value
				}
				route.Strict = &value
			}
			return err
		})
	}
	base := cli.String("base-url", os.Getenv("GX_BASE_URL"), "provider API base URL")
	modelName := cli.String("model", strings.Trim(os.Getenv("GX_MODEL"), " \t\r\n"), "model name")
	var fast, ultra *bool
	for _, name := range []string{"fast", "no-fast", "ultrafast", "no-ultrafast"} {
		cli.BoolFunc(name, "override "+strings.TrimPrefix(name, "no-")+" mode for this launch", func(raw string) error {
			value, err := strconv.ParseBool(raw)
			if err != nil {
				return err
			}
			if strings.HasPrefix(name, "no-") {
				value = !value
			}
			if strings.HasSuffix(name, "ultrafast") {
				ultra = &value
				if value {
					off := false
					fast = &off
				}
			} else {
				fast = &value
				if value {
					off := false
					ultra = &off
				}
			}
			return nil
		})
	}
	var instances int

	cli.Func("instances", "start this many independent interactive conversations", func(raw string) error {
		count, err := strconv.ParseUint(raw, 10, strconv.IntSize-1)
		if err != nil || count == 0 {
			return errors.New("--instances takes a whole number of at least 1")
		}
		instances = int(count)
		return nil
	})
	var agentName string
	cli.Func("profile", "agent profile for an interactive session", func(name string) error {
		if name == "" {
			return errors.New("expected a profile name")
		}
		agentName = name
		return nil
	})
	var effort string
	cli.Func("effort", "reasoning effort level or default", func(value string) error {
		level, err := model.ParseEffort(value)
		if err == nil {
			effort = level
		}
		return err
	})
	envMode, _ := permissionModeEnvironment()
	mode := cli.String("mode", envMode, "auto, ask or full-access")
	cli.StringVar(mode, "permission-mode", *mode, "permission mode for this session")
	for _, option := range []string{"ask", "auto", "full-access", "yolo"} {
		value := option
		if value == "yolo" {
			value = "full-access"
		}
		cli.BoolFunc(option, "select "+value+" permission mode", func(string) error { *mode = value; return nil })
	}
	var directories profile.DirectoryLaunch
	cli.Func("add-dir", "include a workspace directory for this launch (repeatable)", func(path string) error {
		directories.Added = append(directories.Added, path)
		return nil
	})
	cli.BoolVar(&directories.SuppressSaved, "no-additional-dirs", false, "ignore saved additional directories for this launch")
	var placement workspace.ToolPlacement
	cli.Func("tool-placement", "offer a built-in directly or through toolbox: name=direct|toolbox (repeatable)", placement.Set)
	var limits workspace.ContextLimits
	cli.Func("context-limit", "override skill or project instruction limit name=bytes|off (repeatable)", limits.Set)
	args := os.Args[1:]
	relaunched := len(args) > 0 && args[0] == "--upgrade-relaunch"
	var restored *terminal.RelaunchRequest
	if relaunched {
		args = args[1:]
		if len(args) > 0 && strings.HasPrefix(args[0], "--upgrade-roots=") {
			restored = new(terminal.RelaunchRequest)
			if err := json.Unmarshal([]byte(strings.TrimPrefix(args[0], "--upgrade-roots=")), restored); err != nil || len(restored.Members) == 0 || restored.Selected < 0 || restored.Selected >= len(restored.Members) {
				return errors.New("invalid upgrade session group")
			}
			args = args[1:]
		}
	}
	askIndex := askCommandIndex(cli, args)
	isAsk := askIndex >= 0
	var ask askOptions
	if isAsk {
		defer catchAskSIGPIPE()()
		if _, _, err := catalog.parseLaunch(cli, args[:askIndex]); err != nil {
			return err
		}
		args = args[askIndex+1:]
		ask.flags(cli)
	} else {
		cli.Bool("resume", false, "resume a saved session (last, session ID or absolute session folder)")
		for _, alias := range []string{"r", "c", "continue"} {
			cli.Bool(alias, false, "continue a saved session")
		}
	}
	var launch launchOptions
	var parseErr error
	var command []string
	if isAsk {
		parseErr = ask.parseFlags(cli, args)
	} else {
		launch, command, parseErr = catalog.parseLaunch(cli, args)
	}

	if err := parseErr; err != nil {
		if err == flag.ErrHelp {
			if isAsk {
				return catalog.writeCLIHelp(askOutput{file: os.Stdout}, cli, true)
			}
			return catalog.writeCLIHelp(os.Stdout, cli, false)
		}
		var resume resumeDiagnostic
		if errors.As(err, &resume) {
			fmt.Fprintln(os.Stderr, resume)
			return errors.Join(errReported, err)
		}
		return err
	}
	if launch.helpText != "" {
		fmt.Fprintln(os.Stdout, launch.helpText)
		return nil
	}
	var verb, subcommand string
	if len(command) > 0 {
		verb = command[0]
	}
	if len(command) > 1 {
		subcommand = command[1]
	}
	if instances != 0 && (isAsk || verb != "" && !(verb == "session" && subcommand == "resume")) {
		return &usageError{"--instances applies to interactive sessions"}
	}
	resumeID := launch.resumeID
	if verb == "session" && subcommand == "resume" {
		args := command[2:]
		if len(args) == 1 {
			resumeID = args[0]
		}
		launch.resume = true
	}
	launch.resumeLast = resumeID == "last"
	if filepath.IsAbs(resumeID) {
		id, err := session.IDFromFolder(storage, resumeID)
		if err != nil {
			var folder *session.InvalidSessionFolder
			if errors.As(err, &folder) {
				return &usageError{folder.Error()}
			}
			return err
		}
		resumeID = id
	}
	workflow := verb == "pr" || verb == "issue"
	var draftPrompt string
	var createDraft bool
	if workflow {
		defer catchAskSIGPIPE()()
		extra, create, err := workflowOptions(cli, verb, command[1:])
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		if err != nil {
			return err
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		draftPrompt, err = workflowPrompt(ctx, verb, extra)
		stop()
		if err != nil {
			return err
		}
		createDraft = create
	}
	if verb == "help" && subcommand == "acp" || verb == "acp" && (slices.Contains(command, "--help") || slices.Contains(command, "-h")) {
		return printCommandHelp(acpHelp)
	}
	editor := editorLaunch{limits: limits, placement: placement, directories: directories}
	if verb == "acp" {
		if err := parseACPFlags(cli, command[1:], &editor); err != nil {
			if err.Error() != "" {
				fmt.Fprintln(os.Stderr, "gx acp:", err)
			}
			fmt.Fprintln(os.Stderr, "usage:", acpUsage)
			return errors.Join(errReported, err)
		}
	}
	if agentName != "" && (isAsk || verb != "" && !(verb == "session" && subcommand == "resume")) {
		return &usageError{"--profile applies to interactive sessions"}
	}
	if (len(directories.Added) > 0 || directories.SuppressSaved) && verb != "" && verb != "acp" && !workflow && !(verb == "session" && subcommand == "resume") {
		return &usageError{"--add-dir and --no-additional-dirs are only supported for interactive, resume, ask, ACP, PR, and issue launches"}
	}
	// gx also supports inspecting a selected provider with status, doctor,
	// models and usage. Leave launch options available to those commands.
	switch verb {
	case "", "acp", "pr", "issue", "status", "doctor", "models", "usage":
	default:
		if !launch.resume {
			if err := rejectAgentFlags(cli, fast, ultra, route.Strict); err != nil {
				return err
			}
		}
	}
	if verb == "--version" || verb == "-v" {
		if len(command) != 1 {
			fmt.Fprintln(os.Stderr, "usage: gx --version")
			return errors.Join(errReported, &usageError{"usage: gx --version"})
		}
		_, err := fmt.Fprintln(os.Stdout, buildVersion())
		return err
	}
	if verb == "teams" && (slices.Contains(command, "--help") || slices.Contains(command, "-h")) || verb == "help" && subcommand == "teams" {
		return printCommandHelp("gx teams\n\nChoose the Vercel team used by AI Gateway\n\nUsage:\n  gx teams")
	}
	if verb == "teams" && len(command) != 1 {
		fmt.Fprintln(os.Stderr, "usage: gx teams")
		return errors.Join(errReported, &usageError{"invalid arguments"})
	}
	if verb == "help" && subcommand == "usage" || verb == "usage" && (slices.Contains(command, "--help") || slices.Contains(command, "-h")) {
		return printCommandHelp(usageHelp)
	}
	if verb == "balance" {
		verb = "credits"
	}
	if verb == "help" && (subcommand == "credits" || subcommand == "balance") || verb == "credits" && (slices.Contains(command, "--help") || slices.Contains(command, "-h")) {
		return printCommandHelp(creditsHelp)
	}
	if verb == "credits" {
		if err := validateDiagnosticArgs(verb, command[1:]); err != nil {
			return err
		}
		asJSON := slices.Contains(command, "--json")
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		c, err := gateway.FetchCredits(ctx)
		if err != nil {
			if asJSON {
				if e := json.NewEncoder(os.Stdout).Encode(map[string]string{"kind": "credits", "error": err.Error()}); e != nil {
					return e
				}
			} else {
				fmt.Fprintln(os.Stderr, "[credits] error: "+gateway.SafeLine(err.Error()))
			}
			return errReported
		}
		if asJSON {
			return json.NewEncoder(os.Stdout).Encode(c)
		}
		if text := c.Text("[credits] "); text != "" {
			_, err = fmt.Fprintln(os.Stdout, text)
		}
		return err
	}
	if verb == "help" && subcommand == "replay" || verb == "replay" && (slices.Contains(command, "--help") || slices.Contains(command, "-h")) {
		return printCommandHelp(replay.Help)
	}
	if verb == "replay" {
		switch replay.Run(command[1:], os.Stdout, os.Stderr) {
		case 0:
			return nil
		case 2:
			return errors.Join(errReported, &usageError{"invalid replay arguments"})
		default:
			return errReported
		}
	}
	if verb == "completion" {
		return catalog.shellCompletion(cli, command[1:], os.Stdout)
	}
	if verb == "help" && subcommand == "completion" {
		return catalog.shellCompletion(cli, []string{"--help"}, os.Stdout)
	}
	if verb == "help" && subcommand == "status" || verb == "status" && (slices.Contains(command, "--help") || slices.Contains(command, "-h")) {
		return printCommandHelp(`gx status

Show configuration and runtime information.

Usage:
  ` + statusUsage + `

Options:
  --json  Print the current status as JSON`)
	}
	if verb == "help" && subcommand == "doctor" || verb == "doctor" && (slices.Contains(command, "--help") || slices.Contains(command, "-h")) {
		return printCommandHelp(doctorHelp)
	}
	if verb == "help" && subcommand == "permissions" || verb == "permissions" && (slices.Contains(command, "--help") || slices.Contains(command, "-h")) {
		return printCommandHelp(permissionsHelp)
	}
	if verb == "models" && (slices.Contains(command, "--help") || slices.Contains(command, "-h")) {
		return printCommandHelp(modelsHelp)
	}
	if verb == "status" || verb == "doctor" || verb == "permissions" || verb == "models" {
		if err := validateDiagnosticArgs(verb, command[1:]); err != nil {
			return err
		}
	}
	if (verb == "login" || verb == "logout") && (slices.Contains(command, "--help") || slices.Contains(command, "-h")) {
		if verb == "login" {
			return printCommandHelp(loginGuide)
		}
		return printCommandHelp(logoutGuide)
	}
	if (verb == "provider" && (slices.Contains(command, "--help") || slices.Contains(command, "-h"))) || (verb == "help" && subcommand == "provider") {
		return printCommandHelp("gx provider\n\nChoose the model provider used by gx\n\nUsage:\n  gx provider <name>")
	}
	if verb == "provider" {
		if len(command) != 2 {
			fmt.Fprintln(os.Stderr, "usage: gx provider <name>")
			return errors.Join(errReported, &usageError{"invalid arguments"})
		}
		if !profile.ValidProviderName(subcommand) {
			fmt.Fprintln(os.Stderr, "gx provider: expected gateway, google, codex, grok, copilot, anthropic, chat, or a configured name")
			return errors.Join(errReported, &usageError{"invalid provider name"})
		}
	}
	if verb == "help" && (subcommand == "upgrade" || subcommand == "update") || (verb == "upgrade" || verb == "update") && (slices.Contains(command, "--help") || slices.Contains(command, "-h")) {
		return printCommandHelp(upgradeHelp)
	}
	if verb == "help" && subcommand == "slack" || verb == "slack" && (len(command) == 1 || slices.Contains(command, "--help") || slices.Contains(command, "-h")) {
		return printCommandHelp(slackHelp)
	}
	if catalog.mods && verb == "help" && (subcommand == "mod" || subcommand == "mods") {
		return printCommandHelp(modGuide)
	}
	if verb == "help" && subcommand == "workspace" || verb == "workspace" && (slices.Contains(command, "--help") || slices.Contains(command, "-h")) {
		return printCommandHelp(workspaceHelp)
	}
	if verb == "help" && subcommand == "config" {
		return configCommand("", []string{"--help"}, os.Stdout)
	}
	if verb == "help" && subcommand == "session" {
		return printCommandHelp(sessionGuide)
	}
	if verb == "help" && subcommand == "mcp" {
		return printCommandHelp(mcp.Usage)
	}
	if verb == "help" {
		return catalog.writeCLIHelp(os.Stdout, cli, false)
	}
	missingHome := storage == ""
	if missingHome {
		switch {
		case isAsk, verb == "status", verb == "doctor", verb == "permissions":
			dir, cleanup, err := temporaryProfile()
			if err != nil {
				return err
			}
			defer cleanup()
			storage = dir
			ask.missingHome = true
		case verb == "acp", verb == "sessions", verb == "session" && subcommand != "resume", verb == "config", verb == "workspace":
			// These commands validate their arguments before resolving storage.
		case verb == "mcp", verb == "hook", verb == "hooks":
			if !slices.Contains(command, "--help") && !slices.Contains(command, "-h") {
				return homeFailure(os.Stdout, false, verb)
			}
		default:
			return errors.New(homeMessage)
		}
	}
	if verb == "upgrade" || verb == "update" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return upgradeCommand(ctx, storage, command[1:], os.Stdout, upgrade.Run)
	}
	if verb == "slack" {
		options, err := parseCommandArgs(command[1:], []string{"--json"})
		_, asJSON := options.values["--json"]
		if err == nil && (len(options.words) != 1 || !slices.Contains([]string{"install", "status", "refresh"}, options.words[0])) {
			err = errors.New("invalid arguments")
		}
		if err != nil {
			return sessionUsageFailure(os.Stdout, asJSON, "slack", "InvalidSlackArguments", slackUsage, err)
		}
		subcommand = options.words[0]
		if subcommand != "status" {
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			if subcommand == "install" {
				return watchLoginTerminal(ctx, func(ctx context.Context) error {
					return slack.Install(ctx, storage, os.Stdout, os.Stderr, asJSON, mcp.OpenBrowser)
				})
			}
			return slack.Refresh(ctx, storage, os.Stdout, asJSON)
		}
		return slack.Status(storage, os.Stdout, asJSON)
	}
	if verb == "usage" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return usageCommand(ctx, storage, *protocol, command[1:], os.Stdout)
	}
	if verb == "mcp" {
		if subcommand == "call" {
			return mcpCallCommand(command[2:])
		}
		cwd, err := canonicalLaunchDirectory()
		if err != nil {
			return err
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		if subcommand == "login" || subcommand == "add" {
			r := mcp.Runtime{WatchLogin: watchLoginTerminal}
			if subcommand == "login" {
				r.LoginReadLine = terminal.NewPromptReader(os.Stdin)
			}
			defer r.Close()
			err = r.Command(ctx, storage, cwd, command[1:], os.Stdout, os.Stderr)
		} else {
			err = mcp.Command(ctx, storage, cwd, command[1:], os.Stdout, os.Stderr)
		}
		if errors.Is(err, errTerminalHangup) || subcommand == "add" && errors.Is(err, syscall.EIO) && loginTerminalGone() {
			return errTerminalHangup
		}
		if stdoutWriteFailure(err) != nil {
			return err
		}
		if errors.Is(err, mcp.ErrReported) {
			return errReported
		}
		var problem mcp.UsageError
		if errors.As(err, &problem) {
			if problem.Message == mcp.Usage {
				msg := "'" + mcp.CommandDiagnostic(subcommand) + "' isn't a gx mcp command"
				if near := nearestName(subcommand, strings.Fields(completionCommands["mcp"]), 2); near != "" {
					msg += "; did you mean " + near + "?"
				} else {
					msg += "."
				}
				problem.Message = msg
			}
			hint := problem.Hint(subcommand, false)
			if hint != "" && (subcommand == "list" || subcommand == "show") {
				options := command[2:]
				if end := slices.Index(options, "--"); end >= 0 {
					options = options[:end]
				}
				if slices.Contains(options, "--json") {
					if e := json.NewEncoder(os.Stdout).Encode(map[string]string{"kind": "mcp_" + subcommand, "error": strings.TrimPrefix(problem.Error(), "gx mcp "+subcommand+": "), "code": "InvalidLocalSurfaceArgs"}); e != nil {
						return e
					}
					return errors.Join(errReported, &usageError{problem.Error()})
				}
			}
			fmt.Fprintln(os.Stderr, problem)
			if hint != "" {
				fmt.Fprintln(os.Stderr, hint)
			}
			return errors.Join(errReported, &usageError{problem.Error()})
		}
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return errReported
		}
		return nil
	}
	if verb == "mod" || verb == "mods" {
		return modCommand(storage, command[1:], os.Stdout)
	}
	if verb == "workspace" {
		return workspaceCommand(storage, command[1:], os.Stdout)
	}
	if verb == "help" && (subcommand == "hook" || subcommand == "hooks") || (verb == "hook" || verb == "hooks") && (slices.Contains(command, "--help") || slices.Contains(command, "-h")) {
		return printCommandHelp(hookHelp)
	}
	if verb == "hook" || verb == "hooks" {
		signals := []os.Signal{syscall.SIGTERM}
		if !signal.Ignored(os.Interrupt) {
			signals = append(signals, os.Interrupt)
		}
		ctx, stop := signal.NotifyContext(context.Background(), signals...)
		defer stop()
		// Hook reports use multiple formatted writes. Flush also returns the
		// first failed write when an individual formatter ignored its error.
		out := bufio.NewWriter(os.Stdout)
		err := hookCommand(ctx, storage, command[1:], out)
		if writeErr := out.Flush(); writeErr != nil {
			return writeErr
		}
		if err != nil && !errors.Is(err, errReported) {
			fmt.Fprintln(os.Stderr, err)
			return errors.Join(errReported, err)
		}
		return err
	}
	if verb == "config" {
		return configCommand(storage, command[1:], os.Stdout)
	}
	if verb == "sessions" {
		return listSessions(storage, command[1:], os.Stdout)
	}
	if verb == "session" && subcommand != "resume" {
		return sessionCommand(storage, command[1:], os.Stdout)
	}
	var configErr error
	var modeFlag, modelFlag bool
	cli.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "provider":
			ask.providerFlag = true
		case "model":
			modelFlag = true
		case "mode", "permission-mode", "auto", "ask", "full-access", "yolo":
			modeFlag = true
		}
	})
	// Doctor must still run when a bad environment value prevents startup.
	// Keep explicit flag validation unchanged.
	if verb == "doctor" && !modeFlag && !profile.ValidMode(*mode) {
		*mode = ""
	}
	modeOverride := *mode != ""
	if *mode == "" && !modeFlag {
		*mode = "auto"
		if workflow || verb == "" || verb == "acp" && storage != "" || verb == "doctor" || verb == "status" || verb == "permissions" || verb == "session" && subcommand == "resume" {
			dir, err := canonicalLaunchDirectory()
			if err != nil {
				return err
			}
			saved, err := profile.WorkspacePermissionMode(storage, dir)
			if err != nil && verb == "doctor" {
				configErr = err
				saved = "auto"
			} else if err != nil {
				return err
			}
			*mode = saved
		}
	}
	if !profile.ValidMode(*mode) {
		return fmt.Errorf("unknown permission mode %q", *mode)
	}
	if verb == "permissions" {
		return showPermissions(slices.Contains(command, "--json"), *mode, storage, os.Stdout)
	}
	configured := make(map[string]*profile.ModProvider)
	newClient := func(protocol string) *provider.Client {
		client := &provider.Client{Routing: route, Protocol: protocol, Model: *modelName, BaseURL: *base}
		if storage != "" {
			client.AuthPath = filepath.Join(storage, "codex-auth.json")
		}
		if connection := configured[protocol]; connection != nil {
			client.Connection = connection
			client.BaseURL = connection.BaseURL
			return client
		}
		if protocol == "codex" && *base != "" {
			client.APIKey = os.Getenv("GX_API_KEY")
		}
		if protocol == "google" {
			client.APIKey = os.Getenv("GEMINI_API_KEY")
			client.BaseURL = ""
		}
		if protocol == "chat" {
			client.APIKey = env("GX_API_KEY", os.Getenv("OPENAI_API_KEY"))
		}
		return client
	}
	if !isAsk && !launch.resume && (verb == "login" || verb == "logout") {
		return loginCommand(command, storage, defaultProvider(*base), newClient)
	}
	if !isAsk && !launch.resume && verb == "teams" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		err := watchLoginTerminal(ctx, func(ctx context.Context) error {
			return teamCommand(ctx, storage, newClient("gateway").ConnectionID(), defaultProvider(*base))
		})
		if err != nil && !errors.Is(err, errTerminalHangup) {
			fmt.Fprintln(os.Stderr, "gx teams:", err)
			return errReported
		}
		return err
	}
	var connections []profile.ModProvider
	if storage != "" {
		var notes []string
		var release func()
		var settingsErr error
		connections, notes, release, settingsErr = profile.ProviderConnections(storage)
		defer release()
		if verb == "provider" && settingsErr != nil {
			fmt.Fprintln(os.Stderr, "gx provider:", tableText(settingsErr.Error()))
			return errReported
		}
		for _, note := range notes {
			fmt.Fprintln(os.Stderr, "gx:", tableText(note))
		}
	}
	names := []string{"chat", "codex", "gateway"}
	for i := range connections {
		c := &connections[i]
		if !slices.Contains(names, c.Name) {
			names = append(names, c.Name)
			configured[c.Name] = c
		}
	}
	for _, builtin := range []string{"google", "grok", "copilot", "anthropic"} {
		if !slices.Contains(names, builtin) {
			names = append(names, builtin)
		}
	}
	resolveName := func(name string) string {
		if slices.Contains(names, name) {
			return name
		}
		lower := strings.ToLower(name)
		if configured[lower] == nil && slices.Contains(names, lower) {
			return lower
		}
		return name
	}
	*protocol = resolveName(*protocol)
	explicitProvider := *protocol
	if verb == "provider" {
		current := explicitProvider
		var err error
		if current == "" {
			current, err = profile.SelectedProvider(storage)
		}
		if err != nil || current != "" && !profile.ProviderAvailable(storage, names, current) {
			fmt.Fprintln(os.Stderr, "gx provider: could not load settings")
			return errReported
		}
		*protocol = resolveName(subcommand)
		if !profile.ProviderAvailable(storage, names, *protocol) {
			const expected = "expected gateway, google, codex, grok, copilot, anthropic, chat, or a configured name"
			return &usageError{fmt.Sprintf("unknown provider %s; %s under \"providers\" in %s", subcommand, expected, gateway.SafeLine(filepath.Join(storage, "settings.json")))}
		}
	} else if *protocol == "" && storage != "" {
		var saved string
		var err error
		if verb == "acp" {
			saved, err = profile.WorkspaceProvider(storage, "")
		} else {
			saved, err = profile.SelectedProvider(storage)
		}
		if err != nil && verb == "doctor" {
			configErr = errors.Join(configErr, err)
		} else if err != nil {
			return err
		}
		*protocol = saved
	}
	if *protocol == "" {
		*protocol = defaultProvider(*base)
	}
	if !isAsk && !workflow && verb != "acp" && !profile.ProviderAvailable(storage, names, *protocol) {
		if verb != "doctor" {
			if !profile.ValidProviderName(*protocol) {
				return errors.New("invalid provider value")
			}
			return provider.ErrUnknownConfiguredProvider
		}
		configErr = errors.Join(configErr, provider.ErrUnknownConfiguredProvider)
		*protocol = "gateway"
	}

	if isAsk || workflow || verb == "status" || verb == "models" {
		warnings, err := networkWarnings(proxyWarning)
		if err != nil {
			return err
		}
		for _, warning := range warnings {
			prefix := "gx:"
			if isAsk || workflow {
				prefix = "gx ask:"
			}
			fmt.Fprintln(os.Stderr, prefix, "warning:", warning)
		}
	}
	client := newClient(*protocol)
	if verb == "doctor" {
		return runDoctor(func(ctx context.Context) error {
			return doctor(ctx, storage, *mode, client, configErr, command[1:], os.Stdout, proxyWarning, missingHome)
		})
	}
	if verb == "status" {
		return showStatus(storage, *mode, effort, ultra, client, newClient, modelFlag, slices.Contains(command, "--json"), missingHome, os.Stdout)
	}
	if verb == "provider" {
		ctx, stop := askContext()
		defer stop()
		err := selectProvider(ctx, storage, client)
		var interrupted terminal.ExitSignal
		if errors.As(context.Cause(ctx), &interrupted) {
			return interrupted
		}
		return err
	}
	if verb == "models" {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		return listModels(ctx, storage, client, connections, slices.Contains(command, "--json"), os.Stdout)
	}
	ultra, err := launchUltrafast(ultra)
	if err != nil {
		if isAsk {
			return ask.inputFailure(1, "InvalidUltrafastMode", err.Error())
		}
		return err
	}
	if verb == "acp" {
		editor.modelOverride = modelFlag || *modelName != ""
		opts := editorOptions(storage, *mode, modeOverride, effort, fast, ultra, *protocol, explicitProvider, names, newClient, editor)
		opts.StartupWarnings, err = networkWarnings(proxyWarning)
		if err != nil {
			return err
		}
		return acp.Serve(context.Background(), os.Stdin, os.Stdout, opts)
	}
	if isAsk || workflow {
		ask.explicitProvider = explicitProvider
		ask.directories = directories
		ask.placement = placement
		ask.contextLimits = limits
		args := cli.Args()
		var final string
		if workflow {
			args = []string{draftPrompt}
			if createDraft {
				ask.quiet = true
				ask.finalReply = &final
			}
		}
		if err := ask.run(args, storage, client, names, newClient, *mode, effort, fast, ultra); err != nil {
			return err
		}
		if createDraft {
			ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
			defer stop()
			return publishWorkflow(ctx, verb, final)
		}
		return nil
	}
	switch {
	case launch.resume:
	case verb == "":
	default:
		return fmt.Errorf("unknown command %q (use gx -h)", verb)
	}
	cwd, err := canonicalLaunchDirectory()
	if err != nil {
		return err
	}
	// Resolve the requested profile before starting the terminal or opening a session.
	var initialProfile profile.AgentProfile
	if agentName != "" && restored == nil {
		initialProfile, err = profile.LoadAgent(storage, cwd, agentName)
		if err != nil {
			return err
		}
	}
	interactive := term.IsTerminal(os.Stdin.Fd()) && term.IsTerminal(os.Stdout.Fd())
	if !interactive {
		if os.Getenv("GX_LINE_MODE") != "1" {
			fmt.Fprintln(os.Stderr, "gx requires an interactive terminal (TTY).")
			return errReported
		}
	} else {
		if os.Getenv("TERM") == "dumb" {
			return errors.New("TERM=dumb can't show the interactive session; use gx ask, or run gx in a terminal that supports cursor movement")
		}
		cols, rows, err := term.GetSize(os.Stdout.Fd())
		if err != nil || cols <= 0 || rows <= 0 {
			return errors.New("unable to read terminal size")
		}
		if rows < 5 {
			fmt.Fprintln(os.Stderr, "gx needs at least 5 terminal rows.")
			return nil
		}
	}
	repo := repositoryRoot(cwd)
	launchDefaults := terminal.LaunchDefaults{Profile: agentName, Model: *modelName, ModelOverride: modelFlag || *modelName != "", Effort: effort, Connection: client.ConnectionID()}
	if explicitProvider != "" && launchDefaults.Model == "" {
		launchDefaults.Model, err = profile.Model(storage, launchDefaults.Connection)
		if err != nil {
			return err
		}
		// Native chat endpoints can take their model from the named agent profile.
		launchDefaults.ModelFromProfile = !modelFlag && launchDefaults.Model != ""
		launchDefaults.ModelOverride = client.Protocol != "chat" || modelFlag || launchDefaults.Model != ""
		if missing := client.MissingModel(storage, launchDefaults.Model); missing != nil {
			return missing
		}
	}
	startupWarnings, err := networkWarnings(proxyWarning)
	if err != nil {
		return err
	}
	var directoryGroup workspace.DirectoryGroup
	openInstance := func(launch launchOptions, agentName, resumeID string, programResume *terminal.ProgramResume, initialProfile profile.AgentProfile) (*terminal.Terminal, error) {
		client := newClient(*protocol)
		client.Model = launchDefaults.Model
		w, err := directoryGroup.OpenConfigured(repo, client.AuthPath, storage, cwd, directories)
		if err != nil {
			return nil, err
		}
		warnings := append(settingsWarnings(storage), w.SettingsWarnings...)
		for _, warning := range startupWarnings {
			warnings = append(warnings, "warning: "+warning)
		}
		startupWarnings = nil
		if runtime.GOOS == "windows" || !interactive {
			for _, warning := range warnings {
				fmt.Fprintln(os.Stderr, "gx:", warning)
			}
			warnings = nil
		}
		maps.Copy(w.Placement, placement)
		w.ContextLimits.Apply(limits)
		if launch.remembered {
			resumeID, err = session.RememberedSession(storage, cwd)
			if err != nil {
				return nil, err
			}
		}
		var s *session.Session
		if launch.remembered {
			s, err = session.OpenWorkspaceID(storage, cwd, resumeID)
		} else if resumeID != "" && !launch.resumeLast {
			s, err = session.OpenStoredID(storage, cwd, resumeID)
		} else if launch.resume && !launch.pick {
			s, err = session.Open(storage, cwd, true)
		} else {
			var storeErr error
			s, storeErr = session.OpenConversation(storage, cwd)
			if storeErr != nil {
				message := "this conversation will not be saved: " + gateway.SafeLine(storeErr.Error())
				if interactive {
					warnings = append(warnings, "warning: "+message)
				} else {
					fmt.Fprintln(os.Stderr, "gx:", message)
				}
			}
		}
		if err != nil {
			if launch.resume || launch.remembered {
				switch {
				case errors.Is(err, session.ErrNoReadableSessions):
					return nil, errors.New("no readable saved sessions for this workspace, and some saved sessions are unreadable; run `gx doctor` for recovery guidance.")
				case errors.Is(err, session.ErrNoSavedSessions):
					return nil, errors.New("no saved sessions for this workspace.")
				case errors.Is(err, os.ErrNotExist):
					return nil, errors.New("saved session not found.")
				case errors.Is(err, session.ErrInvalidSessionID):
					return nil, errors.New("invalid argument")
				case errors.Is(err, filelock.ErrBusy):
					return nil, errors.New("another gx process may be using this session (running or suspended); check other terminals or run jobs, then use fg or quit that process")
				case errors.Is(err, session.ErrSessionUpdating):
					return nil, errors.New("a saved session has an unfinished update that could not be recovered; run `gx doctor` to identify the affected session")
				case errors.Is(err, session.ErrUnsupportedVersion):
					return nil, errors.New("saved session uses an unsupported version and cannot be resumed by this gx build.")
				case errors.Is(err, session.ErrInvalidSessionFormat):
					return nil, errors.New("saved session is unreadable. Run `gx doctor`; if it is recoverable, use `gx session recover <id>`.")
				}
			}
			return nil, err
		}
		if saved := s.SavedConnection(); provider.ShouldRestoreSessionConnection(saved, explicitProvider) {
			client, err = provider.RestoreSessionClient(saved, client, names, newClient)
			if err != nil {
				s.Close()
				return nil, err
			}
		}
		client.Routing = w.Routing.With(client.Routing)
		ap := s.AgentProfile()
		// Restored siblings already carry their profile definition in the session.
		storedGroupProfile := resumeID != "" && !launch.resume && ap.Name == agentName
		loadProfile := agentName != "" && !storedGroupProfile
		if loadProfile {
			if initialProfile.Name == agentName {
				ap = initialProfile
			} else {
				ap, err = profile.LoadAgent(storage, w.Root, agentName)
			}
			if err == nil {
				err = s.SetAgentProfile(ap)
			}
			if err != nil {
				s.Close()
				return nil, err
			}
		}
		if ap.Name != "main" {
			if ap.Model != "" && !launchDefaults.ModelOverride {
				id := client.SavedModel(s)
				if id == "" || loadProfile {
					id = ap.Model
				}
				client.Model = id
				if err = s.SetModel(client.SessionConnectionID(), id); err != nil {
					s.Close()
					return nil, err
				}
			}
			if ap.Effort != "" && (loadProfile || s.SavedEffort() == "") {
				if err := s.SetEffort(ap.Effort); err != nil {
					s.Close()
					return nil, err
				}
			}
		}
		a := &agent.Agent{HookSurface: "interactive", RememberForContinue: true, Profile: storage, Session: s, Workspace: w, Provider: client, Mode: *mode}
		client.ReasoningEffort = func() string { return a.Session.ReasoningEffort() }
		a.ChildProvider = childProvider(newClient)
		term := terminal.Terminal{HookCommand: hookCommand, ExplicitProvider: explicitProvider, Version: buildVersion(), Build: currentBuild(), ProviderNames: names, ProgramResume: programResume, NewProvider: newClient, FastOverride: fast, UltrafastOverride: ultra, Agent: a, Model: client.Model, Storage: storage, Repo: w.RepositoryRoot, Out: os.Stdout, PickSession: launch.pick, PickProfile: launch.pick && agentName != "", InitialPrompt: launch.prompt}
		term.ConfigWarnings = warnings
		term.LaunchDefaults = launchDefaults
		if profile.ModsEnabled(storage) {
			term.ModCommand = sessionMods
		}
		return &term, nil
	}
	firstProfile := agentName
	if restored != nil {
		firstProfile = restored.Members[0].Profile
		if resumeID != "" {
			firstProfile = ""
		}
	}
	first, err := openInstance(launch, firstProfile, resumeID, programResume, initialProfile)
	if err != nil {
		return err
	}
	var restart terminal.RelaunchRequest
	var restartExe string
	if relaunched {
		if interactive {
			// The old process leaves the conversation visible until this
			// one is ready to redraw it from the restored session.
			fmt.Fprint(os.Stdout, "\x1b[2J\x1b[3J\x1b[H")
		}
		fmt.Fprintf(os.Stdout, "gx has been updated to %s\n", buildVersion())
	}
	if !profile.AutoUpgradeDisabledByEnv() {
		prefs, settingsErr := profile.ReadLaunchPreferences(storage, first.Agent.Workspace.LaunchDirectory)
		if settingsErr != nil {
			first.Agent.Session.Close()
			return settingsErr
		}
		if prefs.Enabled(profile.AutoUpgrade) {
			channel, err := profile.SavedUpdateChannel(storage)
			if err != nil {
				first.Agent.Session.Close()
				return err
			}
			if channel == "" {
				channel = buildChannel
			}
			// Linux may report the old image as deleted after an atomic upgrade.
			path, pathErr := os.Executable()
			if pathErr == nil {
				restartExe, _ = filepath.EvalSymlinks(path)
			}
			updates, stop := upgrade.Background(currentBuild(), channel)
			if updates != nil && restartExe != "" && runtime.GOOS != "windows" {
				first.Relaunch = &restart
			}
			defer stop()
			first.Updates = updates
		}
	}
	err = terminal.RunInstances(os.Stdin, first, launch.resume && !launch.pick, max(1, instances), restored, func(name, id string) (*terminal.Terminal, error) {
		if id == "" && name == "" {
			name = agentName
		}
		return openInstance(launchOptions{}, name, id, nil, profile.AgentProfile{})
	})
	if err != nil || len(restart.Members) == 0 {
		return err
	}
	return &upgradeRestart{exe: restartExe, flags: launch.restartFlags, roots: restart, token: resumeToken}
}

var errTerminalHangup = errors.New("terminal disconnected")

const slackUsage = "gx slack <install|status|refresh> [--json]"
const slackHelp = slackUsage + `

Manage a Slack bot installation on this computer.

  install  Open Slack authorization in the browser and save the bot credentials
  status   Show the local installation
  refresh  Renew the bot credentials

Use --json for machine-readable installation metadata.`

func main() {
	if len(os.Args) > 1 && os.Args[1] == runner.BuiltinSubcommand {
		os.Exit(runner.RunBuiltin(os.Args[2:], os.Stderr))
	}
	if err := run(); err != nil {
		var restart *upgradeRestart
		if errors.As(err, &restart) {
			err = restart.exec()
			if err == nil {
				return
			}
		}

		if errors.Is(err, errTerminalHangup) {
			os.Exit(129)
		}
		var stop terminal.ExitSignal
		if errors.As(err, &stop) {
			// run has flushed the terminal and released the session. Restore
			// the parent-visible signal now that cancellation is durable.
			self, findErr := os.FindProcess(os.Getpid())
			if findErr == nil && !signal.Ignored(syscall.Signal(stop)) && self.Signal(syscall.Signal(stop)) == nil {
				// Signal delivery can race a direct os.Exit on another thread.
				time.Sleep(time.Second)
			}
			os.Exit(128 + int(syscall.Signal(stop)))
		}
		if write := stdoutWriteFailure(err); write != nil {
			if errors.Is(write, syscall.EPIPE) {
				os.Exit(141)
			}
			source := "command"
			var ask *askWriteError
			if errors.As(err, &ask) {
				source = "ask"
			}
			trace := debugtrace.Open("", nil)
			trace.Line("core", "%s output write failed err=WriteFailed cause=%v", source, write.Err)
			trace.Line("core", "command error err=OutputWriteFailed")
			trace.Close()
			fmt.Fprintln(os.Stderr, "gx: couldn't write the output")
			os.Exit(1)
		}
		if !errors.Is(err, errReported) {
			fmt.Fprintln(os.Stderr, "gx:", err)
		}
		var usage *usageError
		if errors.As(err, &usage) {
			os.Exit(2)
		}
		var failure *askFailure
		if errors.As(err, &failure) {
			os.Exit(failure.code)
		}
		os.Exit(1)
	}
}

// Resolve a child against its immediate parent so a later switch at the root
// cannot change the route used by a running child or its descendants.
func childProvider(newClient func(string) *provider.Client) func(agent.Provider, profile.AgentProfile) (agent.Provider, string) {
	return func(parent agent.Provider, p profile.AgentProfile) (agent.Provider, string) {
		client := parent.(*provider.Client)
		protocol := p.Provider
		if protocol == "" {
			protocol = client.Protocol
		}
		child := newClient(protocol)
		if protocol == client.Protocol {
			child.HTTP, child.BaseURL, child.APIKey, child.AuthPath, child.Connection = client.HTTP, client.BaseURL, client.APIKey, client.AuthPath, client.Connection
			child.GoogleCredentialSource = client.GoogleCredentialSource
		}
		child.Model = client.TurnModel()
		if p.Model != "" {
			child.Model = p.Model
		}
		child.Routing = client.Routing
		child.FastMode = func() bool { return p.Speed == "fast" }
		child.UltrafastMode = func() bool { return p.Speed == "ultrafast" }
		child.ReasoningEffort = client.ReasoningEffort
		if p.Effort != "" {
			child.ReasoningEffort = func() string { return p.Effort }
		}
		return child, child.Model
	}
}
