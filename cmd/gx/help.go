package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"text/tabwriter"
)

const modGuideLine = "  mod                        Install and manage mods\n"

const rootGuide = `gx starts an interactive session by default. Use gx ask for one noninteractive request.

Usage:
  gx [flags]
  gx [flags] "<prompt>"
  gx <command> [options]

Commands:
  ask <prompt>               Run one noninteractive request
  pr [context]               Draft a pull request or publish it with --create
  issue [context]            Draft a GitHub issue or publish it with --create
  sessions                   List saved sessions for this workspace
  session <last|id>          Inspect a saved conversation
  session resume [last|id|folder]  Resume the latest or specified session
  session fork <last|id>     Copy a conversation to a new session
  session recover <id>       Recover the verified portion of a damaged session

  login [provider] [--api-key]      Sign in to a model provider
  logout [provider] [--disconnect]  Sign out of a model provider
  provider <name>            Choose the active model provider
  models                     List available models
  teams                      Choose a Vercel AI Gateway team
  credits|balance           Show Vercel AI Gateway credits
  usage [--period <today|7d|month>]  Show provider usage and spend

  status                     Show configuration and runtime information
  doctor                     Diagnose problems in the local installation
  permissions                Show the permission mode and rules
  workspace                  Manage additional workspace directories
  config                     Inspect and change settings
  mcp                        Manage MCP servers and call tools
  slack                      Install, inspect, or refresh the workspace Slack bot
  hook                       Inspect and manage hooks
` + modGuideLine + `  acp                        Start an ACP server over stdio
  upgrade, update            Upgrade gx on the selected release channel
  completion <shell>         Generate bash, zsh, or fish completions
  help                       Show this guide`

const loginUsage = "gx login [vercel|google|codex|grok|copilot|anthropic] [--api-key]"
const logoutUsage = "gx logout [vercel|google|codex|grok] [--disconnect]"

const loginGuide = `gx login

Sign in to Vercel or a selected provider

Usage:
  ` + loginUsage + `

Commands:
  vercel  Vercel AI Gateway (the default when gx can't ask in a terminal)
  google  Sign in with Google (AI Ultra), or paste a Gemini API key with --api-key
  codex   ChatGPT subscription
  grok    Grok subscription
  anthropic Claude subscription through Claude Code
  copilot GitHub Copilot subscription through Copilot CLI

Options:
  --api-key  Paste an AI Gateway or Gemini API key instead of signing in through the browser`

const logoutGuide = `gx logout

Sign out of Vercel or a selected provider session

Usage:
  ` + logoutUsage + `

Commands:
  vercel  Vercel AI Gateway (the default)
  google  Google AI Ultra plan or Gemini API key
  codex   ChatGPT subscription
  grok    Grok subscription

Options:
  --disconnect  Also disconnect your Google Account from gx

gx logout google signs out on this device. Add --disconnect to revoke gx access to your Google Account.
You can delete local gx data separately.`

const sessionUsage = "gx session <last|id|id/agent>|--id <id> [--tail <1-1000>] [--json] | session resume [last|<id>|<folder>] | session fork <last|id>|--id <id> [--json] | session recover <id>|--id <id> [--json]"

const sessionGuide = `gx session

Inspect, resume, fork, or recover saved sessions

Usage:
  ` + sessionUsage + `

Commands:
  last       Inspect the latest session for this workspace
  resume     Resume the latest workspace session, or select one by ID or folder
  fork       Copy a saved or live conversation into a new session
  recover    Copy verified turns from a damaged session into a new session

Options:
  --id <id>        Use an exact session ID, including an ID named last
  --tail <1-1000>  Show the most recent finished turns with their turn numbers
  --json           Emit machine-readable JSON

Use gx sessions --live to find open sessions and their agents. Read a child's
transcript with gx session <id>/<agent>, or add /<agent> to read its child's
transcript. You can inspect a session while another gx process has it open.`

const sessionsUsage = "gx sessions [ls] [--all] [--limit <1-100>] [--cursor <cursor>] [--json] | sessions [ls] --live [--all] [--json] | sessions convert [--json]"

const sessionsGuide = `gx sessions

List saved sessions for the current workspace

Usage:
  ` + sessionsUsage + `

Commands:
  ls       List saved sessions (default)
  convert  Convert every session saved in the previous format

Options:
  --live             List only the sessions a gx process has open now, with their subagents
  --all              List saved sessions across every workspace in this profile
  --limit <1-100>    Set the maximum sessions returned per page
  --cursor <cursor>  Continue from a prior sessions result
  --json             Emit machine-readable JSON instead of text

--live shows each session's state (working, idle, or unknown) and the model saved with it, with its subagents in a tree below it; gx session <id>/<agent> reads one.`

const rootExamples = `Examples:
  gx "Fix the failing test"
  gx ask "Summarize my changes"
  gx session resume last
  gx status --json

Use gx <command> --help for command options.
Use /help inside an interactive session for slash commands.
To report a problem, run /feedback inside gx.`

const askUsage = "gx ask [--permission-mode <mode>|--ask|--auto|--full-access] [--provider <name>] [--model <id>] [--effort <level>] [--fast|--no-fast] [--ultrafast|--no-ultrafast] [--provider-order <a,b,...>] [--provider-strict|--no-provider-strict] [--image PATH] [--system TEXT] [--json] [--stream-events] [--quiet] [--prompt-permissions] [--timeout <seconds>] [--config <key=value>] [--no-save] [--no-color] [--resume <last|<id>|<folder>>] [--] <prompt>"

const askExamples = `Examples:
  gx ask --json "Summarize my changes"
  echo "Summarize my changes" | gx ask --no-save
  gx ask --resume last "Run the tests"

With no prompt arguments, gx reads the prompt from stdin. Use -- before prompt
text that begins with a dash. Global workspace options go before ask.

When stdout is redirected, gx writes assistant Markdown to stdout and tool progress
to stderr. With --json, output holds the accumulated text and final_output holds
the completed reply. Use --stream-events for JSON Lines during the request.`

func (catalog commandCatalog) writeCLIHelp(out io.Writer, cli *flag.FlagSet, ask bool) error {
	if ask {
		return catalog.formatCLIHelp(out, cli, true)
	}
	var guide strings.Builder
	if err := catalog.formatCLIHelp(&guide, cli, false); err != nil {
		return err
	}
	columns, err := strconv.Atoi(os.Getenv("COLUMNS"))
	if err != nil || columns <= 0 {
		columns = 80
	}
	return writeRootGuide(out, guide.String(), max(60, columns))
}

// Root help uses ASCII labels and descriptions separated by padded spaces.
// Keep wrapped descriptions aligned under their first word.
func writeRootGuide(out io.Writer, guide string, columns int) error {
	for _, line := range strings.Split(strings.TrimSuffix(guide, "\n"), "\n") {
		indent := ""
		if strings.HasPrefix(line, "  ") {
			label := line[2:]
			if i := strings.Index(label, "  "); i >= 0 {
				description := strings.TrimLeft(label[i:], " ")
				indent = strings.Repeat(" ", len(line)-len(description))
			}
		}
		for len(line) > columns {
			i := strings.LastIndexByte(line[:columns+1], ' ')
			if i <= len(indent) {
				break
			}
			if _, err := fmt.Fprintln(out, line[:i]); err != nil {
				return err
			}
			line = indent + line[i+1:]
		}
		if _, err := fmt.Fprintln(out, line); err != nil {
			return err
		}
	}
	return nil
}

func (catalog commandCatalog) formatCLIHelp(out io.Writer, cli *flag.FlagSet, ask bool) error {
	command := ""
	if ask {
		command = "ask"
		fmt.Fprintln(out, "gx ask\n\nRun one noninteractive request\n\nUsage:\n  "+askUsage)
	} else {
		guide := rootGuide
		if !catalog.mods {
			guide = strings.Replace(guide, modGuideLine, "", 1)
		}
		fmt.Fprintf(out, "gx %s\n%s\n", buildVersion(), guide)
	}
	fmt.Fprintln(out, "\nFlags:")
	if err := writeFlagGuide(out, cli, command); err != nil {
		return err
	}
	examples := rootExamples
	if ask {
		examples = askExamples
	}
	_, err := fmt.Fprintf(out, "\n%s\n", examples)
	return err
}

// Workspace directory flags go before ask. Session pickers, profiles and
// instance counts are options for interactive sessions.
func askFlagAfterCommand(name string) bool {
	switch name {
	case "add-dir", "no-additional-dirs", "context-limit", "tool-placement", "profile", "instances", "r", "c", "continue":
		return false
	}
	return true
}

func writeFlagGuide(out io.Writer, cli *flag.FlagSet, command string) error {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	cli.VisitAll(func(f *flag.Flag) {
		if command == "ask" && !askFlagAfterCommand(f.Name) {
			return
		}
		name := "--" + f.Name
		value, desc := flag.UnquoteUsage(f)
		switch f.Name {
		case "c", "r":
			return // Printed alongside their long aliases.
		case "continue":
			name = "-c, --continue"
			desc = "Continue the last interactive session in this workspace"
		case "resume":
			if command == "" {
				name = "-r, --resume [last|<id>|<folder>]"
				value = ""
				desc = "Pick a saved session, or resume by ID or folder"
			} else {
				value = "last|<id>|<folder>"
			}
		case "context-limit":
			value, desc = "spec", "Set name=bytes|off (repeatable)"
		case "tool-placement":
			value = "spec"
		case "add-dir", "image":
			value = "path"
		case "profile", "provider":
			value = "name"
		case "model":
			value = "id"
		case "instances":
			value = "n"
		case "mode", "permission-mode":
			value = "mode"
		case "effort":
			value = "level"
		case "config":
			value = "key=value"
		case "provider-order":
			value = "a,b,..."
		case "timeout":
			value = "seconds"
		}
		if value != "" {
			name += " <" + value + ">"
		}
		fmt.Fprintf(w, "  %s\t%s\n", name, desc)
	})
	fmt.Fprintln(w, "  -h, --help\tShow this help")
	if command == "" {
		fmt.Fprintln(w, "  -v, --version\tPrint the gx version and exit")
	}
	return w.Flush()
}
