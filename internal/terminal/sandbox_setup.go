package terminal

import (
	"fmt"
	"os"
	"regexp"
	"strings"

	"gx/internal/profile"
	"gx/internal/runner"
)

var bareCommandWord = regexp.MustCompile(`^[a-zA-Z0-9._/-]+$`)

func sandboxSetup(storage, workspace string, args []string) (prompt, notice string) {
	if len(args) != 1 || args[0] != "setup" {
		return "", "usage: /sandbox setup"
	}
	const readError = "gx could not read its settings, so /sandbox setup did not run."
	enabled, err := profile.ExperimentalEnabled(storage, workspace, profile.SandboxExecution)
	if err != nil {
		return "", readError
	}
	if !enabled {
		return "", "Remote commands are off. Turn them on with `gx config set experimental.sandbox_execution true`."
	}
	team, project, err := profile.SandboxDestination(storage, workspace)
	if err != nil {
		return "", readError
	}
	if team == "" {
		team = "not set"
	}
	if project == "" {
		project = "not set"
	}
	bin, err := os.Executable()
	if err != nil {
		bin = "gx"
	}
	if !bareCommandWord.MatchString(bin) {
		bin = "'" + strings.ReplaceAll(bin, "'", "'\\''") + "'"
	}
	return fmt.Sprintf("Help me choose where gx runs remote shell commands: the Vercel team and project of gx's remote runner.\n"+
		"Current settings:\n- sandbox_team: %s\n- sandbox_project: %s\n- Last destination used: %s\n"+
		"When sandbox_team is not set, gx finds the team itself (from the Vercel CLI's current team or the account's default team) and uses project fx-sandbox when sandbox_project is not set; do not guess the CLI's current team or inspect Vercel CLI files yourself.\n"+
		"1. Show my current choice from the facts above.\n"+
		"2. If the Vercel CLI is installed, list my teams with `vercel teams ls`, and ask me with the ask tool which team to use, with keeping the current choice as one option.\n"+
		"3. Then list the projects of that one team with `vercel project ls --scope <team>`, and ask me which project to use, with fx-sandbox as one option. If a Vercel command waits for a login, stop it and ask me instead.\n"+
		"4. Save my answer with `%[4]s config set sandbox_team <slug>` and `%[4]s config set sandbox_project <name>`, or go back to the defaults with `%[4]s config unset sandbox_team` and `%[4]s config unset sandbox_project`.\n"+
		"gx asks me again before it first copies a repository to a team or project I have not used.", team, project, lastSandboxDestination(storage), terminalFieldText(bin)), ""
}

func lastSandboxDestination(storage string) string {
	cfg, err := runner.ReadConfig(storage)
	if err != nil || cfg.Remote == nil {
		return "none yet"
	}
	return terminalFieldText(cfg.Remote.TeamSlug) + " / " + terminalFieldText(cfg.Remote.ProjectName)
}
