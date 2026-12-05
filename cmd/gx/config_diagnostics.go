package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"gx/internal/profile"
	"gx/schemas"
)

type unknownSetting struct {
	Key        string  `json:"key"`
	File       string  `json:"file"`
	Workspace  *string `json:"workspace"`
	Suggestion *string `json:"suggestion"`
}

func printableSetting(s string) string {
	if strings.IndexFunc(s, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
		return strconv.QuoteToASCII(s)
	}
	return s
}

func (u unknownSetting) String() string {
	msg := fmt.Sprintf("unknown setting %s in %s", printableSetting(u.Key), printableSetting(u.File))
	if u.Workspace != nil {
		msg += " for workspace " + printableSetting(*u.Workspace)
	}
	if u.Suggestion != nil {
		msg += " (did you mean " + *u.Suggestion + "?)"
	}
	return msg
}

// Preserve file order so adjacent diagnostics follow the settings being edited.
func objectFields(raw json.RawMessage) iter.Seq2[string, json.RawMessage] {
	return func(yield func(string, json.RawMessage) bool) {
		d := json.NewDecoder(bytes.NewReader(raw))
		if tok, _ := d.Token(); tok != json.Delim('{') {
			return
		}
		for d.More() {
			tok, err := d.Token()
			key, ok := tok.(string)
			var value json.RawMessage
			if err != nil || !ok || d.Decode(&value) != nil || !yield(key, value) {
				return
			}
		}
	}
}

func settingDiagnostics(storage, cwd string, globalOnly, workspaceOnly, allWorkspaces bool) []unknownSetting {
	found := []unknownSetting{}
	limits := schemas.PropertyNames(false, "context_limits")
	check := func(name, prefix, file string, workspace *string, known []string) {
		if slices.Contains(known, name) {
			return
		}
		u := unknownSetting{Key: prefix + name, File: file, Workspace: workspace}
		if candidate := nearestName(name, known, 2); candidate != "" {
			s := prefix + candidate
			u.Suggestion = &s
		}
		found = append(found, u)
	}
	scan := func(raw json.RawMessage, file string, workspace *string, names []string) {
		for key, value := range objectFields(raw) {
			check(key, "", file, workspace, names)
			if key == "context_limits" && slices.Contains(names, key) {
				for sub := range objectFields(value) {
					check(sub, key+".", file, workspace, limits)
				}
			}
		}
	}
	file := filepath.Join(storage, profile.SettingsFile)
	if os.Getenv("GX_HOME") != "" {
		file = "$GX_HOME/settings.json"
	}
	raw, _ := profile.SettingsJSON(storage)
	if json.Valid(raw) {
		if !workspaceOnly {
			scan(raw, file, nil, schemas.PropertyNames(false, ""))
		}
		if !globalOnly {
			var layers struct{ Workspaces json.RawMessage }
			_ = json.Unmarshal(raw, &layers)
			names := schemas.PropertyNames(false, "workspace")
			root := repositoryRoot(cwd)
			if canonical, err := filepath.EvalSymlinks(root); err == nil {
				root = canonical
			}
			for path, local := range objectFields(layers.Workspaces) {
				if allWorkspaces || path == root {
					scan(local, file, &path, names)
				}
			}
		}
	}
	if !globalOnly && !workspaceOnly {
		project, name, _ := profile.ProjectSettingsJSON(cwd)
		scan(project, name, nil, schemas.PropertyNames(true, ""))
	}
	return found
}
