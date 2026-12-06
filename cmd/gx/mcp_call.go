package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"

	"github.com/charmbracelet/x/term"
	"gx/internal/mcp"
	"gx/internal/mcpbridge"
)

func mcpCallCommand(args []string) error {
	const usage = "usage: gx mcp call TOOL [JSON | -] | list SERVER | search QUERY... | help TOOL"
	if len(args) == 0 {
		return &usageError{usage}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	var result mcpbridge.Reply
	isCall := false
	switch args[0] {
	case "--help", "-h":
		fmt.Println(usage)
		return nil
	case "list", "search", "help":
		if len(args) < 2 || args[0] != "search" && len(args) != 2 {
			return &usageError{usage}
		}
		result = mcpbridge.Query(ctx, args[0], strings.Join(args[1:], " "))
	default:
		if len(args) > 2 {
			return &usageError{usage}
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
			arguments = string(data)
		}
		if len(arguments) > mcpbridge.MaxArguments {
			return &usageError{"mcp call: the arguments exceed 1 MiB"}
		}
		if err := mcp.ValidateCommandArguments(arguments); err != nil {
			return &usageError{"mcp call: " + err.Error()}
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
