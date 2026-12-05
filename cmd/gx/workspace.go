package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"strings"

	"gx/internal/profile"
)

const workspaceUsage = "gx workspace [list|add PATH|remove PATH|clear] [--json]"

type directoryRow struct {
	Path        string `json:"path"`
	Saved       bool   `json:"saved"`
	CommandLine bool   `json:"command_line"`
	Available   bool   `json:"available"`
	Active      bool   `json:"active"`
}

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
		case "--help", "-h":
			_, err := fmt.Fprintln(out, workspaceUsage)
			return err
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
		if !asJSON {
			return &usageError{"usage: " + workspaceUsage}
		}
		if err := json.NewEncoder(out).Encode(map[string]string{"kind": "workspace", "code": "InvalidWorkspaceArgs", "error": "invalid arguments"}); err != nil {
			return err
		}
		return errors.Join(errReported, &usageError{"invalid arguments"})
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
		fmt.Fprintln(os.Stderr, "gx: config user:", err)
		err = nil
	}
	before := len(paths)
	changed := false
	if err == nil && action != "list" {
		paths, changed, err = profile.ChangeDirectories(storage, primary, action, path)
	}
	runtimeChanged := changed && (action != "clear" || before > 0)
	if err != nil {
		if !asJSON {
			return fmt.Errorf("workspace: %w", err)
		}
		code := "WorkspaceSettingsError"
		var e *profile.DirectoryError
		if errors.As(err, &e) {
			code = e.Code
		}
		if err := json.NewEncoder(out).Encode(map[string]string{"kind": "workspace", "code": code, "error": err.Error()}); err != nil {
			return err
		}
		return errReported
	}
	rows := make([]directoryRow, 0, len(paths))
	for _, dir := range paths {
		available := profile.DirectoryAvailable(dir)
		rows = append(rows, directoryRow{Path: dir, Saved: true, Available: available, Active: available})
	}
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
