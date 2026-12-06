package main

import (
	"flag"
	"fmt"
	"io"
	"text/tabwriter"
)

const rootGuide = `Start an interactive coding session in the current workspace.

Usage:
  gx [flags] [<prompt>]
  gx <command> [options]

Commands:
  ask <prompt>               Run one request and exit
  pr [context]               Draft a pull request or publish it with --create
  issue [context]            Draft a GitHub issue or publish it with --create
  sessions                   List saved sessions for this workspace
  session <last|id>          Inspect a saved conversation
  session resume [last|id]   Resume a conversation by ID, folder, or picker
  session fork <last|id>     Copy a conversation to a new session
  session recover <id>       Recover the verified portion of a damaged session

  login, logout              Sign in to or out of a model provider
  provider <name>            Choose the default provider
  models                     List available models
  teams                      Choose a Vercel AI Gateway team
  credits, balance           Show AI Gateway credit balances
  usage                      Show provider usage and spend

  status                     Show configuration and runtime information
  doctor                     Diagnose problems in the local installation
  permissions                Show the permission mode and rules
  workspace                  Manage additional workspace directories
  config                     Inspect and change settings
  mcp                        Manage MCP servers and call tools
  hook                       Inspect and manage hooks
  mod                        Install and manage mods
  acp                        Start an ACP server over stdio
  completion <shell>         Generate bash, zsh, or fish completions
  help                       Show this guide`

const rootExamples = `Examples:
  gx "Fix the failing test"
  gx ask "Summarize my changes"
  gx session resume last
  gx status --json

Use gx <command> --help for command options.
Use /help inside an interactive session for slash commands.`

const askExamples = `Examples:
  gx ask --json "Summarize my changes"
  echo "Summarize my changes" | gx ask --no-save
  gx ask --resume last "Run the tests"

With no prompt arguments, gx reads the prompt from stdin. Use -- before prompt
text that begins with a dash. Global workspace options go before ask.

When stdout is redirected, gx writes assistant Markdown to stdout and tool progress
to stderr. With --json, output holds the accumulated text and final_output holds
the completed reply. Use --stream-events for JSON Lines during the request.`

func writeCLIHelp(out io.Writer, cli *flag.FlagSet, ask bool) error {
	if ask {
		fmt.Fprintln(out, "gx ask [options] [--] <prompt>\n\nRun a single request and exit.")
	} else {
		fmt.Fprintf(out, "gx %s\n%s\n", buildVersion(), rootGuide)
	}
	fmt.Fprintln(out, "\nFlags:")
	if err := writeFlagGuide(out, cli, !ask); err != nil {
		return err
	}
	examples := rootExamples
	if ask {
		examples = askExamples
	}
	_, err := fmt.Fprintf(out, "\n%s\n", examples)
	return err
}

func writeFlagGuide(out io.Writer, cli *flag.FlagSet, root bool) error {
	w := tabwriter.NewWriter(out, 0, 0, 2, ' ', 0)
	cli.VisitAll(func(f *flag.Flag) {
		prefix := "--"
		if len(f.Name) == 1 {
			prefix = "-"
		}
		value, desc := flag.UnquoteUsage(f)
		if value != "" {
			value = " <" + value + ">"
		}
		if root && (f.Name == "r" || f.Name == "resume") {
			value = " [last|id|folder]"
			desc = "pick a saved session or resume the specified one"
		}
		fmt.Fprintf(w, "  %s%s%s\t%s\n", prefix, f.Name, value, desc)
	})
	fmt.Fprintln(w, "  -h, --help\tShow this help")
	if root {
		fmt.Fprintln(w, "  -v, --version\tShow the gx version")
	}
	return w.Flush()
}
