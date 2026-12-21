package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"

	"github.com/charmbracelet/x/term"
	"gx/internal/mcp"
	"gx/internal/mcpbridge"
)

const mcpCallUsage = `usage: gx mcp call TOOL [JSON | -]
       gx mcp call list SERVER
       gx mcp call search QUERY...
       gx mcp call help TOOL

Run an MCP tool from a command started by the gx shell tool. Pass one JSON
object as an argument or use - to read it from stdin. The default is {}.
Stdout contains the tool data. When redirected, stderr summarizes the data.

Use list and search to see available tool names and descriptions, or help
to inspect a tool's arguments. These lookups need no approval. Tool calls
use the same permissions as direct calls. A detached command can wait up
to two minutes for shell interact to follow it.

Exit codes
  0  Success
  1  Call failed
  2  Invalid arguments
  3  No active compatible gx shell command
  4  Too many concurrent calls
  5  Permission denied
  6  Tool returned an error`

func mcpCallInvalid(message string, usage bool) error {
	fmt.Fprintln(os.Stderr, "gx mcp call"+message)
	if usage {
		fmt.Fprintln(os.Stderr, mcpCallUsage)
	}
	return errors.Join(errReported, &usageError{message})
}

func mcpCallCommand(args []string) error {
	before := args
	if i := slices.Index(args, "--"); i >= 0 {
		before = args[:i]
	}
	if slices.Contains(before, "--help") || slices.Contains(before, "-h") {
		fmt.Println(mcpCallUsage)
		return nil
	}
	for _, arg := range before {
		if len(arg) > 1 && strings.HasPrefix(arg, "-") {
			if strings.HasPrefix(arg, "--") {
				arg, _, _ = strings.Cut(arg, "=")
			}
			return mcpCallInvalid(": unknown flag "+mcp.CommandDiagnostic(arg), true)
		}
	}
	if len(before) != len(args) {
		return mcpCallInvalid(" takes no command after --.", true)
	}
	if len(args) == 0 {
		return mcpCallInvalid(" needs a TOOL, or list, search, or help.", true)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	var result mcpbridge.Reply
	isCall := false
	switch args[0] {
	case "list", "help":
		if len(args) != 2 || args[1] == "" {
			if args[0] == "list" {
				return mcpCallInvalid(" list needs one server NAME.", true)
			}
			return mcpCallInvalid(" help needs one TOOL.", true)
		}
		result = mcpbridge.Query(ctx, args[0], args[1])
	case "search":
		query := strings.Trim(strings.Join(args[1:], " "), " ")
		if query == "" {
			return mcpCallInvalid(" search needs a QUERY.", true)
		}
		result = mcpbridge.Query(ctx, "search", query)
	default:
		if len(args) > 2 {
			return mcpCallInvalid(" needs a TOOL and at most one JSON argument.", true)
		}
		isCall = true
		arguments := "{}"
		if len(args) == 2 {
			arguments = args[1]
		}
		if arguments == "-" {
			data, err := io.ReadAll(io.LimitReader(os.Stdin, mcpbridge.MaxArguments+1))
			if err != nil {
				return err
			}
			if len(data) > mcpbridge.MaxArguments {
				return mcpCallInvalid(fmt.Sprintf(": the arguments on stdin are larger than %d bytes.", mcpbridge.MaxArguments), false)
			}
			arguments = string(data)
		}
		if err := mcp.ValidateCommandArguments(arguments); err != nil {
			return mcpCallInvalid(": "+err.Error(), false)
		}
		result = mcpbridge.Call(ctx, args[0], arguments)
	}
	if result.Code != 0 {
		fmt.Fprintln(os.Stderr, "gx mcp call:", mcp.CommandDiagnostic(result.Text))
		return errors.Join(errReported, &askFailure{result.Code, errors.New(result.Text)})
	}
	if _, err := io.WriteString(os.Stdout, result.Text); err != nil {
		return err
	}
	if isCall && !term.IsTerminal(os.Stdout.Fd()) {
		fmt.Fprintln(os.Stderr, "gx mcp call:", mcp.CommandSummary(result.Text))
	}
	return nil
}
