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
	"runtime/debug"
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

const doctorUsage = "gx doctor [--json] [--fix] [--deep]"

type doctorCheck struct {
	Group  string `json:"-"`
	Name   string `json:"name"`
	Status string `json:"status"`
	Detail string `json:"detail"`
	Fix    string `json:"fix,omitempty"`
}

type diagnosis struct {
	Kind        string        `json:"kind"`
	OK          int           `json:"ok_count"`
	Warnings    int           `json:"warn_count"`
	Failures    int           `json:"fail_count"`
	Version     string        `json:"version"`
	Workspace   string        `json:"workspace"`
	Model       string        `json:"model"`
	Auth        string        `json:"auth"`
	Refreshable bool          `json:"auth_refreshable"`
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

	auth := c.Status(nil).Auth
	d.Auth, d.Refreshable = auth.Source, auth.Refreshable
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

func doctor(parent context.Context, storage, mode string, c *provider.Client, configErr error, args []string, out io.Writer) error {
	cwd, err := canonicalLaunchDirectory()
	if err != nil {
		return err
	}
	d := diagnosis{Kind: "doctor", Workspace: cwd, Mode: mode, Model: c.Model, Version: "(devel)"}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		d.Version = info.Main.Version
	}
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
	exe, err := os.Executable()
	if err == nil {
		d.add("Install", "install", "ok", "gx "+d.Version+" at "+exe, "")
		if other, err := exec.LookPath("gx"); err == nil {
			a, e1 := os.Stat(exe)
			b, e2 := os.Stat(other)
			if e1 == nil && e2 == nil && !os.SameFile(a, b) {
				d.add("Install", "install", "warn", "another gx at "+other+" is on PATH", "keep the intended gx first on PATH")
			}
		}
	}
	if profile.RetiredSkillSettingActive(storage, cwd) {
		file := configSettingsPath(storage)
		d.add("Config", "config", "fail", file+" is ignored: "+profile.RetiredSkillDiagnostic, "fix or remove "+file+", then run gx doctor again")
	} else if configErr != nil {
		d.add("Config", "config", "fail", configErr.Error(), "check the profile and workspace settings")
	} else {
		d.add("Config", "config", "ok", "configuration loaded", "")
	}
	if issue := shortcutDiagnostic(storage); issue != "" {
		file := configSettingsPath(storage)
		d.add("Config", "config", "warn", file+": "+issue, "fix or remove "+file+", then run gx doctor again")
	}
	d.checkHooks(storage)
	for _, theme := range profile.ThemeCatalog(storage) {
		if theme.Diagnostic != "" {
			d.add("Themes", "theme", "warn", theme.Diagnostic, "fix the theme file or select another with /theme")
		}
	}
	unknown, ignored := settingDiagnostics(storage, cwd, false, false, true)
	for _, issue := range ignored {
		d.add("Config", "config", "warn", issue.file+": "+ignoredSettingDetail(issue.key), issue.fix)
	}
	for _, issue := range unknown {
		d.add("Config", "config", "warn", issue.String(), "check the setting name")
	}
	d.checkProvider(storage, c)
	ctx, cancel := context.WithTimeout(parent, 5*time.Second)
	defer cancel()
	type mcpResult struct {
		health mcp.Health
		probes []mcp.Probe
	}
	result := make(chan mcpResult, 1)
	go func() { h, p := mcp.CheckHealth(ctx, storage, cwd); result <- mcpResult{h, p} }()
	toolsDone := make(chan diagnosis, 1)
	go func() { var local diagnosis; local.tools(ctx, cwd); toolsDone <- local }()
	deep := slices.Contains(args, "--deep")
	scanCtx := ctx
	if deep {
		scanCtx = parent
	}
	d.sessions(scanCtx, storage, repositoryRoot(cwd), deep)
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
	report, err := session.DiagnoseSessions(ctx, storage, repo, deep)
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

func (d *diagnosis) tools(ctx context.Context, cwd string) {
	git, err := exec.LookPath("git")
	if err != nil {
		d.add("Tools", "git", "warn", "git is unavailable", "install git")
		return
	}
	run := func(name string, args ...string) error {
		cmd := exec.CommandContext(ctx, name, args...)
		cmd.Dir = cwd
		cmd.Env = append(os.Environ(), "GH_PROMPT_DISABLED=1", "GH_NO_UPDATE_NOTIFIER=1", "GIT_TERMINAL_PROMPT=0")
		subprocess.Configure(cmd)
		return cmd.Run()
	}
	if run(git, "rev-parse", "--git-dir") != nil {
		d.add("Tools", "git", "warn", "this folder is outside a git repository", "run gx inside a repository")
		return
	}
	d.add("Tools", "git", "ok", "git is installed and this folder is in a repository", "")
	gh, err := exec.LookPath("gh")
	if err != nil {
		d.add("Tools", "gh", "warn", "gh is unavailable", "install GitHub CLI")
		return
	}
	if run(gh, "repo", "view", "--json", "nameWithOwner") != nil {
		d.add("Tools", "gh", "warn", "gh could not access this repository", "check the repository remote and gh auth status")
		return
	}
	d.add("Tools", "gh", "ok", "gh can access this repository", "")
}

func (d diagnosis) text(out io.Writer) error {
	var b strings.Builder
	fmt.Fprintf(&b, "gx doctor  gx %s\n\n  Workspace    %s\n  Model        %s\n  Auth         %s\n  Permissions  %s\n", statusText(d.Version), statusText(d.Workspace), statusText(d.Model), statusText(d.Auth), statusText(d.Mode))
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
