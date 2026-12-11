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
	"strings"
	"text/tabwriter"

	"gx/internal/gateway"
	"gx/internal/profile"
)

const hookHelp = "gx hook log [--limit N] [--json]\ngx hook test EVENT [--match VALUE] [--input JSON] [--json]\ngx hook list [--json]\ngx hook show ID [--json]\ngx hook trust [--json]\ngx hook untrust [--json]\ngx hook disable ID [--json]\ngx hook enable ID [--json]"

func hookCommand(ctx context.Context, storage string, args []string, out io.Writer) error {
	jsonMode := slices.Contains(args, "--json")
	args = slices.DeleteFunc(slices.Clone(args), func(s string) bool { return s == "--json" })
	// The log limit can precede the verb, as in "hook --limit 1 log".
	for i := 0; i < len(args); i++ {
		if args[i] == "--limit" {
			i++
			continue
		}
		if strings.HasPrefix(args[i], "--limit=") {
			continue
		}
		if args[i] == "log" && i > 0 {
			args = append([]string{"log"}, append(args[:i], args[i+1:]...)...)
		}
		break
	}
	verb := ""
	if len(args) > 0 {
		verb = args[0]
	}
	if verb == "ls" {
		verb = "list"
	}
	stateCommand := verb == "enable" || verb == "disable"
	takesID := stateCommand || verb == "show"
	kind := "hook_" + verb
	if stateCommand {
		kind = "hook_state"
	} else if verb == "" || !slices.Contains([]string{"show", "trust", "untrust", "list", "test", "log"}, verb) {
		kind = "hook"
	}
	usage := func(code, msg string) error {
		e := &usageError{msg}
		if !jsonMode {
			return e
		}
		if err := json.NewEncoder(out).Encode(map[string]string{"kind": kind, "code": code, "error": msg}); err != nil {
			return err
		}
		return errors.Join(errReported, e)
	}
	if verb == "log" {
		return hookLogCommand(storage, args[1:], jsonMode, out, usage)
	}
	if verb == "test" {
		return sampleHookCommand(ctx, storage, args[1:], jsonMode, out, usage)
	}
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") {
			return usage("InvalidHookFlag", "unknown flag "+arg)
		}
	}
	switch {
	case verb == "":
		return usage("HookNeedsCommand", "needs a command: list, show, trust, untrust, enable, disable, test, or log")
	case kind == "hook":
		return usage("UnknownHookCommand", "unknown command "+verb)
	case takesID && len(args) == 1:
		return usage("HookNeedsId", verb+" needs the hook ID")
	case verb == "trust" && len(args) > 1:
		return usage("HookTrustTakesNoId", "trust takes no hook ID: it trusts every hook in this folder")
	case takesID && len(args) > 2 || !takesID && len(args) > 1:
		return usage("TooManyHookArgs", "got too many arguments")
	}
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
	if stateCommand {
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
