package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"

	"gx/internal/gateway"
	"gx/internal/profile"
)

const hookHelp = `gx hook

Usage
  gx hook <command> ... [--json]

Commands
  list        List workspace hooks and whether each can run
  show ID     Inspect the event, matcher, command, source and trust status
  trust       Approve current hook definitions and project servers in .mcp.json
  untrust     Revoke folder approval for hooks and project servers
  enable ID   Restore a disabled hook in this workspace
  disable ID  Stop a hook from running in this workspace
  test EVENT  Run matching hooks with optional --match VALUE and --input JSON
  log         Show recent runs and decisions (default 20, override with --limit N)

A manual test can run untrusted commands. Inspect them with gx hook list first.`

func hookKind(word string) string {
	switch word {
	case "ls", "list":
		return "hook_list"
	case "enable", "disable":
		return "hook_state"
	case "show", "test", "trust", "untrust", "log":
		return "hook_" + word
	}
	return "hook"
}

func hookSuggestion(word string) string {
	q := strings.ToLower(word)
	if q == "" {
		return ""
	}
	for _, name := range strings.Fields("list show trust untrust enable disable test log") {
		if strings.Contains(name, q) {
			return name
		}
		if name[0] != q[0] {
			continue
		}
		i := 0
		for j := 0; j < len(name); j++ {
			if name[j] == q[i] {
				i++
				if i == len(q) {
					return name
				}
			}
		}
	}
	return ""
}

type hookOptions struct {
	jsonMode, hasMatch bool
	match, input       string
}

func hookCommand(ctx context.Context, storage string, raw []string, out io.Writer) error {
	// Before dispatch, fx infers the error format from the original argv.
	jsonMode := slices.Contains(raw, "--json")
	word := ""
	for _, arg := range raw {
		if !strings.HasPrefix(arg, "-") {
			word = arg
			break
		}
	}
	kind := hookKind(word)
	usage := func(code, msg string) error {
		if !jsonMode {
			const hint = "usage: gx hook <command> ..."
			if msg == "unknown flag" {
				return &usageError{hint}
			}
			if strings.HasPrefix(msg, "gx hook test: ") {
				return &usageError{msg}
			}
			return &usageError{"gx hook: " + msg + "\n" + hint}
		}
		if err := json.NewEncoder(out).Encode(map[string]string{"kind": kind, "code": code, "error": msg}); err != nil {
			return err
		}
		return errors.Join(errReported, &usageError{msg})
	}
	opts := hookOptions{input: "{}"}
	var args []string
	var hasInput, hasLimit, literal bool
	limitText := "20"
	invalid := func(msg string) error {
		if len(args) > 2 && jsonMode {
			return usage("TooManyHookArgs", msg)
		}
		return usage("InvalidHookFlag", msg)
	}
	for i := 0; i < len(raw); i++ {
		arg := raw[i]
		if literal || arg == "-" || !strings.HasPrefix(arg, "-") {
			args = append(args, arg)
			if len(args) > 2 && !jsonMode {
				return usage("TooManyHookArgs", "got too many arguments")
			}
			continue
		}
		if arg == "--" {
			literal = true
			continue
		}
		flag, value, inline := strings.Cut(arg, "=")
		switch flag {
		case "--json":
			if inline {
				return invalid("--json doesn't take a value")
			}
			opts.jsonMode = true
		case "--match", "--input", "--limit":
			if !inline {
				i++
				if i == len(raw) {
					return invalid(flag + " needs a value")
				}
				value = raw[i]
			}
			switch flag {
			case "--match":
				opts.match, opts.hasMatch = value, true
			case "--input":
				opts.input, hasInput = value, true
			case "--limit":
				limitText, hasLimit = value, true
			}
		default:
			return invalid(unknownFlag(arg, []string{"--json", "--match", "--input", "--limit"}).Error())
		}
	}
	if len(args) == 0 {
		return usage("HookNeedsCommand", "needs a command: list, show, trust, untrust, enable, disable, test, or log")
	}
	verb := args[0]
	if verb == "ls" {
		verb = "list"
	}
	takesID := verb == "enable" || verb == "disable" || verb == "show"
	switch {
	case len(args) > 2:
		return usage("TooManyHookArgs", "got too many arguments")
	case (opts.hasMatch || hasInput) && verb != "test" || hasLimit && verb != "log":
		return invalid("unknown flag")
	case hookKind(verb) == "hook":
		return usage("UnknownHookCommand", unknownName("command", word, hookSuggestion(word)).Error())
	case takesID && len(args) == 1:
		return usage("HookNeedsId", verb+" needs the hook ID")
	case verb == "trust" && len(args) > 1:
		return usage("HookTrustTakesNoId", "trust takes no hook ID: it trusts every hook in this folder")
	case verb == "test":
		if len(args) == 1 {
			return usage("HookTestNeedsEvent", "test needs an event name, such as PreToolUse")
		}
		kind, jsonMode = "hook_test", opts.jsonMode
		return sampleHookCommand(ctx, storage, args[1], opts, out, usage)
	case !takesID && len(args) > 1:
		return usage("TooManyHookArgs", "got too many arguments")
	case verb == "log":
		digits := strings.TrimPrefix(limitText, "+")
		limit, err := strconv.ParseUint(strings.ReplaceAll(digits, "_", ""), 10, 64)
		if err != nil || limit == 0 || strings.HasPrefix(digits, "_") || strings.HasSuffix(digits, "_") {
			return usage("InvalidHookLimit", "--limit must be a positive whole number")
		}
		return hookLogCommand(storage, limit, opts.jsonMode, out)
	}
	return workspaceHookCommand(ctx, storage, verb, args, opts.jsonMode, out)
}

func workspaceHookCommand(ctx context.Context, storage, verb string, args []string, jsonMode bool, out io.Writer) error {
	kind := hookKind(verb)
	root, err := os.Getwd()
	if err != nil {
		return err
	}
	var list profile.HookInventory
	var mcpChanged bool
	switch verb {
	case "enable", "disable":
		err = profile.SetHookDisabled(ctx, storage, root, args[1], verb == "disable")
	case "list", "show":
		list, err = profile.LoadHooks(storage, root)
	case "trust", "untrust":
		list, err = profile.ChangeHookTrust(ctx, storage, root, verb == "trust")
		if err == nil {
			if verb == "trust" {
				stat, e := os.Stat(filepath.Join(list.Workspace, ".mcp.json"))
				if e == nil && stat.Mode().IsRegular() {
					err = profile.TrustWorkspaceMCP(storage, list.Workspace)
					mcpChanged = err == nil
				}
			} else {
				mcpChanged, err = profile.RevokeWorkspaceMCP(storage, list.Workspace)
			}
			if err != nil {
				msg := "trusted the hooks, but could not trust the servers in .mcp.json"
				if verb == "untrust" {
					msg = "took back the hooks' trust, but could not take back the servers in .mcp.json"
				}
				err = &profile.HookCommandError{Code: "McpTrustNotSaved", Message: msg + ": " + err.Error()}
			}
		}
	default:
		return &usageError{hookHelp}
	}
	if err == nil && verb == "show" {
		for _, h := range list.Hooks {
			if h.ID == args[1] {
				return showHook(out, h, jsonMode)
			}
		}
		err = &profile.HookCommandError{Code: "UnknownHook", Message: fmt.Sprintf("No hook with id %q for this workspace.", args[1])}
	}
	if err != nil {
		var problem *profile.HookCommandError
		if jsonMode && errors.As(err, &problem) {
			if err := json.NewEncoder(out).Encode(map[string]any{"kind": kind, "code": problem.Code, "error": problem.Message}); err != nil {
				return err
			}
			return errReported
		}
		return err
	}
	if kind == "hook_state" {
		file := filepath.Join(storage, profile.HooksTrustFile)
		if jsonMode {
			return json.NewEncoder(out).Encode(map[string]any{"kind": "hook_state", "id": args[1], "disabled": verb == "disable", "file": file})
		}
		action := "Enabled"
		if verb == "disable" {
			action = "Disabled"
		}
		_, err := fmt.Fprintf(out, "%s hook %s for this workspace. Saved to %s.\n", action, gateway.SafeLine(args[1]), gateway.SafeLine(file))
		return err
	}
	if verb == "list" {
		if jsonMode {
			return json.NewEncoder(out).Encode(struct {
				Kind string `json:"kind"`
				profile.HookInventory
			}{"hook_list", list})
		}
		state := ""
		if !list.Enabled {
			state = " (experimental.hooks is off: no hook runs)"
		}
		fmt.Fprintf(out, "Hooks for %s%s\n", gateway.SafeLine(list.Workspace), state)
		if len(list.Hooks) == 0 {
			fmt.Fprintln(out, "No hooks for this workspace.")
			fmt.Fprintf(out, "gx reads hook files from:\n  %s\n  %s\n", gateway.SafeLine(filepath.Join(storage, "hooks.json")), gateway.SafeLine(filepath.Join(list.Workspace, ".gx", "hooks.json")))
		} else {
			counts := map[string]int{}
			table := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
			fmt.Fprintln(table, "ID\tEVENT\tMATCHER\tSTATUS\tFILE")
			for _, h := range list.Hooks {
				counts[h.Status]++
				matcher := "-"
				if h.Matcher != nil {
					matcher = *h.Matcher
				}
				fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\n", h.ID, gateway.SafeLine(h.Event), gateway.SafeLine(matcher), hookStatusText(h.Status), gateway.SafeLine(h.File))
			}
			if err := table.Flush(); err != nil {
				return err
			}
			noun := "hooks"
			if len(list.Hooks) == 1 {
				noun = "hook"
			}
			fmt.Fprintf(out, "\n%d %s: %d running, %d waiting for trust", len(list.Hooks), noun, counts["trusted"], counts["waiting"])
			for _, state := range []string{"changed", "disabled"} {
				if counts[state] > 0 {
					fmt.Fprintf(out, ", %d %s", counts[state], state)
				}
			}
			fmt.Fprint(out, ".")
			if !list.Refused && counts["waiting"]+counts["changed"] > 0 {
				fmt.Fprint(out, " Run gx hook trust to trust them.")
			}
			fmt.Fprintln(out)
		}
		for _, p := range list.Problems {
			fmt.Fprintln(out, gateway.SafeLine(p.String()))
		}
		return nil
	}
	result := map[string]any{"kind": "hook_" + verb, "file": filepath.Join(storage, profile.HooksTrustFile), "folder": list.Workspace, "mcp": mcpChanged}
	if verb == "trust" {
		type fileRow struct {
			Path  string           `json:"path"`
			Hooks []map[string]any `json:"hooks"`
		}
		files := []fileRow{}
		ids := []string{}
		review := list.FolderReview()
		if !jsonMode && len(review.Hooks) == 0 && !mcpChanged {
			_, err := fmt.Fprintf(out, "No hooks in this folder wait for trust: %s\n", gateway.SafeLine(list.Workspace))
			return err
		}
		if !jsonMode {
			fmt.Fprintf(out, "Trusted this folder: %s\n", gateway.SafeLine(list.Workspace))
		}
		lastLayer := ""
		for _, h := range review.Hooks {
			ids = append(ids, h.ID)
			if len(files) == 0 || files[len(files)-1].Path != h.File || lastLayer != h.Layer {
				lastLayer = h.Layer
				files = append(files, fileRow{Path: h.File})
				if !jsonMode {
					shown := h.File
					if rel, e := filepath.Rel(list.Workspace, h.File); e == nil && filepath.IsLocal(rel) {
						shown = rel
					}
					fmt.Fprintf(out, "  %s\n", gateway.SafeLine(shown))
				}
			}
			file := &files[len(files)-1]
			file.Hooks = append(file.Hooks, map[string]any{"id": h.ID, "event": h.Event, "matcher": h.Matcher, "command": h.Command})
			if !jsonMode {
				fmt.Fprintf(out, "    %s", h.Event)
				if h.Matcher != nil {
					fmt.Fprintf(out, " %s", gateway.SafeLine(*h.Matcher))
				}
				fmt.Fprintf(out, ": %s\n", gateway.SafeLine(h.Command))
			}
		}
		if !jsonMode && mcpChanged {
			fmt.Fprintln(out, "Trusted the servers in .mcp.json.")
		}
		if !jsonMode {
			fmt.Fprintf(out, "Saved to %s.\n", gateway.SafeLine(filepath.Join(storage, profile.HooksTrustFile)))
		}
		result["trusted"] = ids
		result["files"] = files
	} else if !jsonMode {
		switch {
		case mcpChanged:
			fmt.Fprintf(out, "Removed the trust of this folder: its hooks and the servers in .mcp.json. They wait for trust again in %s.\n", gateway.SafeLine(list.Workspace))
		case list.TrustChanged:
			fmt.Fprintf(out, "Removed the trust of this folder: %s.\n", gateway.SafeLine(list.Workspace))
		default:
			fmt.Fprintf(out, "This folder was not trusted: %s.\n", gateway.SafeLine(list.Workspace))
		}
	}
	if verb == "untrust" {
		result["removed"] = list.TrustChanged || mcpChanged
	}
	if jsonMode {
		return json.NewEncoder(out).Encode(result)
	}
	return nil
}

func hookStatusText(status string) string {
	switch status {
	case "trusted":
		return "runs"
	case "waiting":
		return "waits for trust"
	}
	return status
}

func showHook(out io.Writer, h profile.Hook, jsonMode bool) error {
	seconds := float64(h.TimeoutMS) / 1000
	if jsonMode {
		details := struct {
			profile.Hook
			Type    string   `json:"type"`
			Timeout float64  `json:"timeout_seconds"`
			Failure string   `json:"on_failure"`
			Named   []string `json:"named_files"`
			Dropped int      `json:"named_files_dropped"`
		}{h, "command", seconds, h.OnFailure, []string{}, 0}
		return json.NewEncoder(out).Encode(map[string]any{"kind": "hook_show", "hook": details})
	}
	matcher := "none"
	if h.Matcher != nil {
		matcher = *h.Matcher
	}
	_, err := fmt.Fprintf(out, "id: %s\nevent: %s\nmatcher: %s\ncommand: %s\nlayer: %s\nfile: %s\nstatus: %s\ntype: command\ntimeout_seconds: %g\non_failure: %s\n", h.ID, h.Event, gateway.SafeLine(matcher), gateway.SafeLine(h.Command), h.Layer, gateway.SafeLine(h.File), hookStatusText(h.Status), seconds, h.OnFailure)
	return err
}
