package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gx/internal/profile"
)

const workspaceUsage = "gx workspace [list|add PATH|remove PATH|clear] [--json]"

const workspaceHelp = `gx workspace

Manage additional workspace directories

Usage:
  ` + workspaceUsage + `

Commands:
  list         List the primary and additional directories (default)
  add PATH     Persist an existing additional directory
  remove PATH  Remove an additional directory
  clear        Remove all additional directories

Options:
  --json  Emit machine-readable JSON instead of text

Additional directories are stored for the current primary workspace.`

func workspaceCommand(storage string, args []string, out io.Writer) error {
	var words []string
	asJSON, unknown := false, false
parse:
	for i, arg := range args {
		switch arg {
		case "--":
			words = append(words, args[i+1:]...)
			break parse
		case "--json":
			asJSON = true
		default:
			if strings.HasPrefix(arg, "-") {
				unknown = true
			}
			words = append(words, arg)
		}
	}
	action, path := "list", ""
	if len(words) > 0 {
		action = words[0]
	}
	if len(words) == 2 {
		path = words[1]
	}
	valid := (action == "list" || action == "clear") && len(words) <= 1 || (action == "add" || action == "remove") && len(words) == 2 && path != ""
	if !valid || unknown {
		return sessionUsageFailure(out, asJSON, "workspace", "InvalidWorkspaceArgs", workspaceUsage, errors.New("invalid arguments"))
	}
	if storage == "" {
		if action != "list" {
			return homeFailure(out, asJSON, "workspace")
		}
		dir, cleanup, err := temporaryProfile()
		if err != nil {
			return err
		}
		defer cleanup()
		storage = dir
	}
	primary, err := os.Getwd()
	if err != nil {
		return err
	}
	primary, err = filepath.EvalSymlinks(primary)
	if err != nil {
		return err
	}
	paths, err := profile.SavedDirectories(storage, primary)
	if errors.Is(err, profile.ErrInvalidDirectories) {
		fmt.Fprintln(os.Stderr, "gx: config user: invalid_additional_directories; key=additional_directories;", err)
		err = nil
	}
	launch, _ := (profile.DirectoryLaunch{}).Canonical(primary)
	before, rowsErr := launch.Rows(paths)
	if err == nil {
		err = rowsErr
	}
	changed := false
	if err == nil && action != "list" {
		paths, changed, err = launch.Change(storage, primary, action, path)
	}

	if err != nil {
		if !asJSON {
			fmt.Fprintln(os.Stderr, "gx workspace:", err)
			return errors.Join(errReported, err)
		}
		code := "WorkspaceSettingsError"
		var reconciliation profile.DirectoryReconciliation
		if errors.As(err, &reconciliation) {
			code = "SettingsCommitIndeterminate"
		}
		var e *profile.DirectoryError
		if errors.As(err, &e) {
			code = e.Code
		}
		if err := json.NewEncoder(out).Encode(map[string]string{"kind": "workspace", "code": code, "error": err.Error()}); err != nil {
			return err
		}
		return errReported
	}
	rows, err := launch.Rows(paths)
	if err != nil {
		return err
	}
	runtimeChanged := !slices.Equal(before, rows)
	if asJSON {
		result := map[string]any{"kind": "workspace", "action": action, "changed": changed, "primary_directory": primary, "limit": profile.DirectoryLimit, "saved_suppressed": false, "additional_directories": rows}
		if action != "list" {
			result["saved_changed"] = changed
			result["runtime_changed"] = runtimeChanged
			result["launch_flag_can_restore"] = false
		}
		if path != "" {
			result["path"] = path
		}
		return json.NewEncoder(out).Encode(result)
	}

	fmt.Fprintf(out, "[workspace] primary=%s\n[workspace] saved_suppressed=false limit=%d\n", tableText(primary), profile.DirectoryLimit)
	if action != "list" {
		fmt.Fprintf(out, "[workspace] %s saved_changed=%t runtime_changed=%t launch_flag_can_restore=false\n", strings.TrimSpace(action+" "+tableText(path)), changed, runtimeChanged)
	}

	if len(rows) == 0 {
		_, err = fmt.Fprintln(out, "[workspace] additional directories: (none)")
		return err
	}
	fmt.Fprintln(out, "[workspace] additional directories:")
	for _, r := range rows {
		fmt.Fprintf(out, " - %s saved=true command_line=false available=%t active=%t\n", tableText(r.Path), r.Available, r.Active)
	}
	return nil
}
