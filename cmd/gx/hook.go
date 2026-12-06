package main

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"text/tabwriter"

	"gx/internal/gateway"
	"gx/internal/profile"
)

const hookHelp = "gx hook list [--json]\ngx hook trust [--json]\ngx hook untrust [--json]"

func hookCommand(storage string, args []string, out io.Writer) error {
	jsonMode := slices.Contains(args, "--json")
	args = slices.DeleteFunc(slices.Clone(args), func(s string) bool { return s == "--json" })
	if len(args) != 1 {
		return &usageError{hookHelp}
	}
	cwd, err := os.Getwd()
	if err != nil {
		return err
	}
	root := cwd
	verb := args[0]
	if verb == "ls" {
		verb = "list"
	}
	var list profile.HookInventory
	switch verb {
	case "list":
		list, err = profile.LoadHooks(storage, root)
	case "trust", "untrust":
		list, err = profile.ChangeHookTrust(context.Background(), storage, root, verb == "trust")
	default:
		return &usageError{hookHelp}
	}
	if err != nil {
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
		table := tabwriter.NewWriter(out, 0, 4, 2, ' ', 0)
		fmt.Fprintln(table, "ID\tEVENT\tMATCHER\tSTATUS\tFILE")
		for _, h := range list.Hooks {
			matcher := "-"
			if h.Matcher != nil {
				matcher = *h.Matcher
			}
			status := h.Status
			if status == "trusted" {
				status = "runs"
			}
			if status == "waiting" {
				status = "waits for trust"
			}
			fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s\n", h.ID, gateway.SafeLine(h.Event), gateway.SafeLine(matcher), status, gateway.SafeLine(h.File))
		}
		if err := table.Flush(); err != nil {
			return err
		}
		for _, p := range list.Problems {
			fmt.Fprintln(out, gateway.SafeLine(p))
		}
		return nil
	}
	result := map[string]any{"kind": "hook_" + verb, "file": filepath.Join(storage, profile.HooksTrustFile), "folder": list.Workspace}
	if verb == "trust" {
		type fileRow struct {
			Path  string           `json:"path"`
			Hooks []map[string]any `json:"hooks"`
		}
		files := []fileRow{}
		ids := []string{}
		if !jsonMode {
			fmt.Fprintf(out, "Trusted this folder: %s\n", gateway.SafeLine(list.Workspace))
		}
		for _, h := range list.Hooks {
			if h.Status == "trusted" {
				continue
			}
			ids = append(ids, h.ID)
			if len(files) == 0 || files[len(files)-1].Path != h.File {
				files = append(files, fileRow{Path: h.File})
			}
			file := &files[len(files)-1]
			file.Hooks = append(file.Hooks, map[string]any{"id": h.ID, "event": h.Event, "matcher": h.Matcher, "command": h.Command})
			if !jsonMode {
				fmt.Fprintf(out, "  %s %s: %s (%s)\n", h.ID, h.Event, gateway.SafeLine(h.Command), gateway.SafeLine(h.File))
			}
		}
		result["trusted"] = ids
		result["files"] = files
	} else if !jsonMode {
		fmt.Fprintf(out, "Removed the trust of this folder: %s.\n", gateway.SafeLine(list.Workspace))
	}
	if verb == "untrust" {
		result["removed"] = list.FolderTrusted
	}
	if jsonMode {
		return json.NewEncoder(out).Encode(result)
	}
	return nil
}
