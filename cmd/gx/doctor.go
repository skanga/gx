package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"gx/internal/mcp"
	"gx/internal/profile"
	"gx/internal/provider"
	"gx/internal/session"
	"gx/internal/subprocess"
	"gx/internal/workspace"
)

const doctorTimeout = 5 * time.Second

const doctorUsage = "gx doctor [--json] [--fix] [--deep]"

const doctorHelp = `gx doctor

Check the local setup and suggest fixes for problems

Usage:
  ` + doctorUsage + `

Options:
  --json  Print the checks and suggested fixes as JSON
  --fix   Remove old terminal and session-files folders whose session is gone
  --deep  Check saved session files without the usual time limit`

type doctorCheck struct {
	Group  string `json:"-"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"`
}

type diagnosis struct {
	missingHome bool
	Kind        string        `json:"kind"`
	OK          int           `json:"ok_count"`
	Warnings    int           `json:"warn_count"`
	Failures    int           `json:"fail_count"`
	Version     string        `json:"version"`
	Workspace   string        `json:"workspace"`
	Model       string        `json:"model"`
	Auth        string        `json:"auth"`
	Refreshable bool          `json:"auth_refreshable"`
	Team        string        `json:"team,omitempty"`
	Expired     bool          `json:"auth_expired,omitempty"`
	Mode        string        `json:"permission_mode"`
	Limit       uint64        `json:"agent_step_limit"`
	Checks      []doctorCheck `json:"checks"`
	MCP         mcp.Health    `json:"mcp"`
}

func (d *diagnosis) add(group, name, status, detail, fix string) {
	d.Checks = append(d.Checks, doctorCheck{group, name, status, detail, fix})
	switch status {
	case "ok":
		d.OK++
	case "warn":
		d.Warnings++
	case "fail":
		d.Failures++
	}
}

func (d *diagnosis) skillCheck(issue workspace.SkillDiagnostic) {
	place := issue.Path
	if issue.ModName != "" {
		place = "mod " + issue.ModName + ": " + place
	}
	var detail, fix string
	switch issue.Cause {
	case "incomplete_root":
		detail, fix = "could not be read, so some skills may be missing", "fix access to that folder"
	case "linked_candidate_unavailable":
		detail, fix = "was skipped: its link does not lead to a readable folder", "repair or remove the link"
	case "unreadable":
		detail, fix = "was skipped: SKILL.md cannot be read", "fix the file type or permissions of SKILL.md"
	case "frontmatter_too_long":
		detail, fix = "was skipped: its frontmatter is too large", "shorten its name and description"
	default:
		detail, fix = "was skipped: its SKILL.md frontmatter is invalid", "use one safe name and a short description in its frontmatter"
	}
	d.add("Config", "skills", "warn", place+" "+detail, fix)
}

func (d *diagnosis) checkProvider(storage string, c *provider.Client) {
	d.Model = diagnosticModel(c, d.Model)
	if err := c.MissingModel(storage, d.Model); err != nil {
		fix := "gx provider " + c.Protocol
		if c.Connection != nil {
			fix = `save a model under "models" in ` + configSettingsPath(storage)
		}
		d.add("Config", "startup", "fail", err.Error(), fix)
	} else if d.Model == "" {
		d.add("Config", "startup", "warn", "no model selected", "set GX_MODEL or select a model with /model")
	} else {
		d.add("Config", "startup", "ok", fmt.Sprintf("resolved model=%s, permission_mode=%s, agent_step_limit=%d", d.Model, d.Mode, d.Limit), "")
	}

	auth := diagnosticAuth(c, c.Status(nil).Auth, d.missingHome)
	d.Auth, d.Refreshable, d.Team = auth.Source, auth.Refreshable, auth.Team
	d.Expired = auth.Expired
	status, detail, fix := "ok", auth.Source+" is configured", ""
	login := "gx login " + c.Protocol
	switch {
	case c.Connection != nil:
		detail = "connection " + c.Protocol + " uses auth type "
		switch {
		case auth.Help != "":
			status, detail, fix = "fail", auth.Help, "check the connection's auth in "+configSettingsPath(storage)
		case len(c.Connection.Command) > 0:
			program := c.Connection.Command[0]
			resolved, err := exec.LookPath(program)
			detail += "command (" + statusText(program)
			switch {
			case err != nil || !filepath.IsAbs(resolved):
				status, fix = "fail", "check providers."+c.Protocol+".auth.command in "+configSettingsPath(storage)+" or PATH"
				detail += ", not found or not executable)"
			case filepath.IsAbs(program):
				detail += ", executable)"
			default:
				detail += ", resolved to " + statusText(resolved) + ")"
			}
		default:
			detail += "none"
			for _, send := range c.Connection.Sends {
				if strings.EqualFold(send.Header, "Authorization") {
					detail = "connection " + c.Protocol + " uses auth type bearer (" + send.Env + ")"
					break
				}
			}
		}
	case c.Protocol == "chat":
		detail = "configured endpoint uses " + auth.Source
		if c.BaseURL == "" && c.APIKey == "" {
			status, detail, fix = "fail", "OpenAI credentials are missing", "set OPENAI_API_KEY or choose a configured provider"
		}
	default:
		switch c.Protocol {
		case "google":
			login = "set GEMINI_API_KEY"
		case "gateway":
			login = "gx login"
		}
		if auth.Source == "missing" || auth.Source == "unavailable" {
			detail = c.MissingCredentialHelp(storage)
			if detail == "" {
				detail = auth.Help
			}
			if detail == "" {
				detail = auth.Source + " credentials for " + c.Protocol
			}
			status, fix = "fail", login
		} else {
			if auth.Expired {
				status, fix = "warn", login
				detail += "; session expired"
			}
			detail += fmt.Sprintf("; refreshable=%t", auth.Refreshable)
		}
	}
	d.add("Auth and model", "auth", status, detail, fix)
}

func (d *diagnosis) checkInstall() {
	exe, err := os.Executable()
	if err != nil {
		d.add("Install", "install", "warn", "gx "+d.Version+" could not find its own binary", "reinstall gx and run gx doctor again")
		return
	}
	d.add("Install", "install", "ok", "gx "+d.Version+" at "+exe+" ("+buildChannel+" channel)", "")
	name := "gx"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	// Inspect every PATH entry without executing any of the candidates.
	self, _ := os.Stat(exe)
	seen := map[string]bool{}
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		if dir == "" {
			continue
		}
		candidate := filepath.Join(dir, name)
		info, err := os.Stat(candidate)
		if err != nil || !info.Mode().IsRegular() || self != nil && os.SameFile(self, info) {
			continue
		}
		absolute, err := filepath.Abs(candidate)
		if err != nil {
			continue
		}
		real, err := filepath.EvalSymlinks(absolute)
		if err != nil || seen[real] {
			continue
		}
		seen[real] = true
		d.add("Install", "install", "warn", "another gx at "+candidate+" is on PATH; a shell may run it instead of this one", "remove the copy you do not use, so one gx is on PATH")
	}
}

func (d *diagnosis) checkSettings(storage, cwd string, configErr error) {
	layers := profile.DiagnoseSettings(storage, cwd)
	var loaded []string
	var rejected []profile.SettingsStatus
	for _, layer := range layers {
		if layer.File == profile.SettingsFile {
			layer.File = configSettingsPath(storage)
			if profile.RetiredSkillSettingActive(storage, cwd) {
				layer.Err = errors.New(profile.RetiredSkillDiagnostic)
			}
		}
		if layer.Err != nil {
			rejected = append(rejected, layer)
		} else {
			loaded = append(loaded, layer.File)
		}
	}
	switch {
	case configErr != nil && len(rejected) == 0:
		d.add("Config", "config", "fail", configErr.Error(), "check the profile and workspace settings")
	case len(loaded) > 0:
		d.add("Config", "config", "ok", "loaded config from "+strings.Join(loaded, ", "), "")
	case len(rejected) == 0:
		d.add("Config", "config", "ok", "no config files; gx uses its defaults and env overrides", "")
	}
	for _, layer := range rejected {
		d.add("Config", "config", "fail", layer.File+" is ignored: "+layer.Err.Error(), "fix or remove "+layer.File+", then run gx doctor again")
	}
}

func (d *diagnosis) checkEnvironment() {
	value, key := permissionModeEnvironment()
	if _, set := os.LookupEnv(key); set && !profile.ValidMode(value) {
		d.add("Config", "env", "warn", key+"="+value+" is not a mode; gx uses "+d.Mode, "set it to ask, auto, or full-access, or unset it")
	}
	if raw, set := os.LookupEnv(profile.StepEnv); set {
		if _, ok := profile.ParseLimit(profile.StepSetting, strings.TrimSpace(raw)); !ok {
			used := "no step limit"
			if d.Limit != 0 {
				used = fmt.Sprint(d.Limit)
			}
			d.add("Config", "env", "warn", profile.StepEnv+"="+raw+" is not a whole number; gx uses "+used, "set it to a whole number, or unset it")
		}
	}
}

func doctor(parent context.Context, storage, mode string, c *provider.Client, configErr error, args []string, out io.Writer, proxyWarning string, missingHome bool) error {
	progress := newDoctorProgress(slices.Contains(args, "--json"))
	defer progress.clear()
	cwd, err := canonicalLaunchDirectory()
	if err != nil {
		return err
	}
	d := diagnosis{Kind: "doctor", Workspace: cwd, Mode: mode, Model: c.Model, Version: buildVersion()}
	if d.Model == "" {
		d.Model, err = profile.Model(storage, c.ConnectionID())
		configErr = errors.Join(configErr, err)
	}
	w, err := workspace.OpenConfigured(repositoryRoot(cwd), c.AuthPath, storage, cwd, profile.DirectoryLaunch{})
	configErr = errors.Join(configErr, err)
	if w != nil {
		d.Workspace, d.Limit = w.Root, w.MaxAgentSteps
		for _, warning := range w.SettingsWarnings {
			d.add("Config", "config", "warn", warning, "check the effort setting in settings.json")
		}
		_, diagnostics, release := w.DiscoverSkillsPinned()
		release()
		for _, issue := range diagnostics.Items {
			d.skillCheck(issue)
		}
	}
	d.add("", "workspace", "ok", "using workspace "+d.Workspace, "")
	d.checkInstall()
	d.checkSettings(storage, cwd, configErr)
	if proxyWarning != "" {
		d.add("Config", "env", "warn", proxyWarning, "set the proxy variable to an http:// proxy URL, or unset it")
	}
	warning, err := applyGatewayOverride()
	if err != nil {
		return err
	}
	if warning != "" {
		d.add("Config", "env", "warn", warning, "set GX_GATEWAY_BASE_URL to a loopback http:// address with a port, or unset it")
	}
	d.checkEnvironment()
	if issue := shortcutDiagnostic(storage); issue != "" {
		file := configSettingsPath(storage)
		d.add("Config", "config", "warn", file+": "+issue, "fix or remove "+file+", then run gx doctor again")
	}
	d.checkHooks(storage)
	for _, detail := range profile.ModProfileClashes(storage) {
		d.add("Config", "profiles", "warn", detail, "disable or remove one of those mods, or define the profile in $GX_HOME/agents")
	}
	for _, theme := range profile.ThemeCatalog(storage) {
		if theme.ModClash != "" {
			d.add("Themes", "themes", "warn", theme.ModClash+", so neither loads", "disable or remove one of those mods, or place the theme in $GX_HOME/themes")
		} else if theme.Diagnostic != "" {
			d.add("Themes", "themes", "warn", theme.Diagnostic+", so /theme can't use it", "fix the file, or remove it")
		}
	}
	unknown, ignored := settingDiagnostics(storage, cwd, false, false, true)
	for _, issue := range ignored {
		d.add("Config", "config", "warn", issue.file+": "+ignoredSettingDetail(issue.key), issue.fix)
	}
	for _, issue := range unknown {
		d.add("Config", "config", "warn", issue.String(), "check the setting name")
	}
	d.missingHome = missingHome
	d.checkProvider(storage, c)
	ctx, cancel := context.WithTimeout(parent, doctorTimeout)
	defer cancel()
	finishCatalog := d.startCatalog(ctx, c)
	type mcpResult struct {
		health mcp.Health
		probes []mcp.Probe
	}
	result := make(chan mcpResult, 1)
	mcpReady := make(chan int, 1)
	ghReady := make(chan bool, 1)
	go func() {
		h, p := mcp.CheckHealthWithProgress(ctx, storage, cwd, doctorTimeout, func(n int) { mcpReady <- n })
		result <- mcpResult{h, p}
	}()
	toolsDone := make(chan diagnosis, 1)
	go func() { var local diagnosis; local.tools(ctx, cwd, ghReady); toolsDone <- local }()
	progress.wait(d.catalogLabel(c), <-mcpReady, <-ghReady)
	deep := slices.Contains(args, "--deep")
	scanCtx := ctx
	if deep {
		scanCtx = parent
	}
	if missingHome {
		d.add("Sessions", "state", "warn", "failed to inspect sessions: HomeNotSet", "set HOME, then run gx doctor again")
	} else {
		d.checkSessions(scanCtx, storage, cwd, deep, progress.sessions)
	}
	sweep, sweepErr := session.SweepOrphans(scanCtx, storage, slices.Contains(args, "--fix"))
	if sweep.Removable > 0 {
		d.add("Sessions", "session", "warn", fmt.Sprintf("%d old terminal or side folder(s) whose session is gone can be removed", sweep.Removable), "gx doctor --fix")
	}
	if sweep.Removed > 0 {
		d.add("Sessions", "session", "ok", fmt.Sprintf("removed %d terminal or side folder(s) whose session is gone", sweep.Removed), "")
	}
	if sweep.Kept > 0 || sweepErr != nil {
		detail := fmt.Sprintf("%d terminal or side folder(s) could not be inspected or removed", sweep.Kept)
		if sweepErr != nil {
			detail = "could not finish session cleanup: " + sweepErr.Error()
		}
		d.add("Sessions", "session", "warn", detail, "check the session folder permissions and rerun gx doctor")
	}
	for _, check := range (<-toolsDone).Checks {
		d.add(check.Group, check.Name, check.Status, check.Detail, check.Fix)
	}
	finishCatalog()
	m := <-result
	d.MCP = m.health
	if m.health.InspectionError != nil {
		d.add("Tools", "mcp_config", "fail", *m.health.InspectionError, "check the MCP configuration files")
	}
	for _, issue := range m.health.Issues {
		file := ".mcp.json"
		if strings.HasPrefix(issue, "$GX_HOME/") {
			file = "$GX_HOME/mcp.json"
		}
		d.add("Tools", "mcp_config", "fail", issue, "fix "+file+", then run gx doctor again")
	}
	for _, p := range m.probes {
		d.add("Tools", "mcp", p.Status, p.Detail, p.Fix)
	}
	progress.clear()
	if parent.Err() != nil {
		return parent.Err()
	}
	if slices.Contains(args, "--json") {
		err = json.NewEncoder(out).Encode(d)
	} else {
		err = d.text(out)
	}
	if err != nil {
		return err
	}
	if d.Failures > 0 {
		return errReported
	}
	return nil
}

func (d *diagnosis) sessions(ctx context.Context, storage, repo string, deep bool) {
	d.checkSessions(ctx, storage, repo, deep, nil)
}
func (d *diagnosis) checkSessions(ctx context.Context, storage, repo string, deep bool, progress func(int, int)) {
	report, err := session.DiagnoseSessionsWithProgress(ctx, storage, repo, deep, progress)
	if err != nil && ctx.Err() == nil {
		d.add("Sessions", "state", "fail", err.Error(), "check GX_HOME and its permissions")
		return
	}
	d.add("Sessions", "state", "ok", "sessions ready", "")
	if report.Saved.Skipped > 0 {
		d.add("Sessions", "sessions", "warn", fmt.Sprintf("%d unreadable session records", report.Saved.Skipped), "inspect the saved session files")
	}
	for _, id := range report.Damaged {
		fix := "gx session recover " + id
		d.add("Sessions", "session", "warn", fmt.Sprintf("session %s has a damaged log; `%s` copies its good turns", id, fix), fix)
	}
	for _, s := range report.NativeFailures {
		d.add("Sessions", "session", "fail", s.ID+": "+s.Reason, "gx session recover "+s.ID)
	}
	for _, p := range report.Problems {
		detail := fmt.Sprintf("session %s saved by an older fx can't be converted: %s; ", p.ID, p.Reason)
		fix := ""
		if p.WithoutRules || p.GoodTurns {
			fix = "gx session recover " + p.ID
			detail += "`" + fix + "` copies "
			if p.WithoutRules {
				detail += "its conversation without its saved permission rules"
			} else {
				detail += "its good turns"
			}
		} else {
			detail += "nothing in it can be copied, so it is kept as it is"
		}
		d.add("Sessions", "session", "warn", detail, fix)
	}
	for _, child := range report.Kept {
		d.add("Sessions", "session", "ok", fmt.Sprintf("session %s, a subagent an older fx saved, is kept as it is: %s", child.ID, child.Reason), "")
	}
	if ctx.Err() != nil {
		d.add("Sessions", "sessions", "warn", "session check interrupted", "gx doctor --deep")
	}
	if report.Truncated {
		d.add("Sessions", "session", "warn", fmt.Sprintf("session diagnostics truncated after %d session directories to keep doctor bounded", session.DoctorSessionLimit), "run gx session ID to check a session doctor did not reach")
	}
	if report.Retained > 0 {
		d.add("Sessions", "sessions", "ok", fmt.Sprintf("%d earlier session folder(s) under %s keep files their conversion left out", report.Retained, report.Directory), "")
	}
	if report.Convertible > 0 {
		d.add("Sessions", "sessions", "ok", fmt.Sprintf("%d session(s) saved by an older fx will be converted when first opened", report.Convertible), "")
	}
	if n := len(report.Saved.Sessions); n > 0 {
		d.add("Sessions", "sessions", "ok", fmt.Sprintf("%d saved session(s); latest=%s", n, report.Saved.Sessions[0].ID), "")
	} else if report.Convertible == 0 && len(report.Problems) == 0 && ctx.Err() == nil {
		d.add("Sessions", "sessions", "ok", "no saved sessions yet", "")
	}
}

func (d *diagnosis) tools(ctx context.Context, cwd string, ready chan<- bool) {
	defer close(ready)
	marker, err := os.Stat(filepath.Join(repositoryRoot(cwd), ".git"))
	if err != nil || !(marker.IsDir() || marker.Mode().IsRegular()) {
		d.add("Tools", "git", "warn", "this folder is not in a git repository; gx pr and gx issue need one", "run git init here, or run gx in a repository")
		return
	}
	gh, err := exec.LookPath("gh")
	if errors.Is(err, exec.ErrNotFound) {
		ready <- false
		d.checkGit(ctx, cwd)
		d.add("Tools", "gh", "warn", "GitHub CLI not found on PATH; gx pr --create and gx issue --create need it", "install gh from https://cli.github.com")
		return
	}
	var cmd *exec.Cmd
	if err == nil {
		cmd = exec.CommandContext(ctx, gh, "repo", "view", "--json", "url")
		cmd.Dir = cwd
		cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1", "GIT_TERMINAL_PROMPT=0")
		subprocess.Configure(cmd)
		err = cmd.Start()
	}
	ready <- err == nil
	d.checkGit(ctx, cwd)
	if err == nil {
		err = cmd.Wait()
	}
	const seeWhy = "run gh repo view to see why"
	var exit *exec.ExitError
	switch {
	case err == nil:
		d.add("Tools", "gh", "ok", "gh can use this repository", "")
	case ctx.Err() == context.DeadlineExceeded:
		d.add("Tools", "gh", "warn", "gh repo view did not answer in 5 s", seeWhy)
	case !errors.As(err, &exit):
		d.add("Tools", "gh", "warn", "GitHub CLI could not start: "+err.Error(), "gh --version")
	case exit.ExitCode() == 4:
		d.add("Tools", "gh", "warn", "gh is not signed in for this repository", "gh auth login")
	case exit.ExitCode() < 0:
		d.add("Tools", "gh", "warn", "gh repo view ended early ("+exit.String()+")", seeWhy)
	default:
		d.add("Tools", "gh", "warn", "gh could not use this repository", seeWhy)
	}
}

func (d *diagnosis) checkGit(ctx context.Context, cwd string) {
	git := workflowGitExecutable()
	warn := func(detail, fix string) {
		if ctx.Err() != nil {
			detail, fix = "git did not answer gx's checks in time", "run gx doctor again"
		}
		d.add("Tools", "git", "warn", detail, fix)
	}
	if git == "" {
		warn("git was not found where gx looks for it, such as /usr/bin/git; gx pr and gx issue need it", "install git")
		return
	}
	run := func(args ...string) (string, error) {
		cmd := exec.CommandContext(ctx, git, args...)
		cmd.Dir = cwd
		cmd.Env = []string{"GIT_TERMINAL_PROMPT=0", "LC_ALL=C"}
		for _, key := range []string{"HOME", "SystemRoot", "USERPROFILE", "XDG_CONFIG_HOME", "GIT_CONFIG_GLOBAL", "GIT_CONFIG_SYSTEM", "GIT_CONFIG_NOSYSTEM"} {
			if value, ok := os.LookupEnv(key); ok {
				cmd.Env = append(cmd.Env, key+"="+value)
			}
		}
		var out gitOutput
		cmd.Stdout = &out
		subprocess.Configure(cmd)
		err := cmd.Run()
		return out.buf.String(), err
	}
	version, err := run("--version")
	var major, minor uint
	if n, scanErr := fmt.Sscanf(version, "git version %d.%d", &major, &minor); err != nil || scanErr != nil || n != 2 {
		warn("gx could not read the version of git", "git --version")
		return
	}
	if major < 2 || major == 2 && minor < 25 {
		warn("git is too old for gx", "update git")
		return
	}
	reported, probeErr := run("rev-parse", "--absolute-git-dir")
	if probeErr == nil {
		dir := strings.TrimSpace(reported)
		head, _ := os.Lstat(filepath.Join(dir, "HEAD"))
		if head != nil && head.Mode()&os.ModeSymlink != 0 || filepath.Clean(dir) == filepath.Clean(cwd) {
			warn("git would use a different repository than the one gx read here", "check GIT_DIR and GIT_WORK_TREE")
			return
		}
	}
	// Read local filter names separately. Hooks can also come from a user's
	// included config. Git 2.25 supports both listings.
	if probeErr == nil {
		keys, err := run("config", "--local", "--includes", "--null", "--name-only", "--list")
		if err != nil {
			warn("gx could not read this repository's git config", "git config --list --show-origin")
			return
		}
		if unsupportedGitName(keys, "filter") {
			warn("this repository's git config names a filter gx cannot turn off, so gx does not run git here", "rename that filter in the repository's git config so its name has no =")
			return
		}
	}
	keys, err := run("config", "--null", "--name-only", "--list")
	if err != nil {
		if probeErr != nil {
			warn("gx could not read this repository's git config", "git config --list --show-origin")
		} else {
			warn("gx could not list the hooks your git config defines", `git config --get-regexp '^hook\..*\.command$'`)
		}
		return
	}
	if unsupportedGitName(keys, "hook") {
		warn("your git config names a hook with = in its name, which gx cannot turn off", "rename that hook so its name has no =")
		return
	}
	d.add("Tools", "git", "ok", "git is installed and this folder is in a repository", "")
}

func unsupportedGitName(keys, section string) bool {
	for _, key := range strings.Split(keys, "\x00") {
		rest, ok := strings.CutPrefix(key, section+".")
		last := strings.LastIndexByte(rest, '.')
		if !ok || last < 0 {
			continue
		}
		name := rest[:last]
		switch section {
		case "filter":
			if name == "" || strings.Contains(name, "=") {
				return true
			}
		case "hook":
			if rest[last+1:] == "command" && strings.Contains(name, "=") {
				return true
			}
		}
	}
	return false
}

func (d diagnosis) text(out io.Writer) error {
	var b strings.Builder
	auth := statusText(d.Auth)
	if d.Team != "" {
		auth += " · team " + statusText(d.Team)
	}
	fmt.Fprintf(&b, "gx doctor  gx %s\n\n  Workspace    %s\n  Model        %s\n  Auth         %s\n  Permissions  %s\n", statusText(d.Version), statusText(d.Workspace), statusText(d.Model), auth, statusText(d.Mode))
	limit := "none"
	if d.Limit != 0 {
		limit = fmt.Sprint(d.Limit)
	}
	fmt.Fprintf(&b, "  Step limit   %s\n  MCP          %d servers\n", limit, len(d.MCP.Servers))
	for _, group := range []string{"Install", "Config", "Themes", "Auth and model", "Sessions", "Tools"} {
		fmt.Fprintf(&b, "\n%s\n", group)
		for _, c := range d.Checks {
			if c.Group != group {
				continue
			}
			mark := "✓"
			if c.Status == "warn" {
				mark = "!"
			} else if c.Status == "fail" {
				mark = "✗"
			}
			fmt.Fprintf(&b, "  %s %-10s %s\n", mark, c.Name, statusText(c.Detail))
			if c.Fix != "" {
				fmt.Fprintf(&b, "               fix: %s\n", statusText(c.Fix))
			}
		}
	}
	fmt.Fprintf(&b, "\n%d ok · %d %s · %d %s\n", d.OK, d.Warnings, plural(d.Warnings, "warning"), d.Failures, plural(d.Failures, "failure"))
	_, err := io.WriteString(out, b.String())
	return err
}
func plural(n int, word string) string {
	if n == 1 {
		return word
	}
	return word + "s"
}
