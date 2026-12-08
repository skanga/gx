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

// Profile controls may appear in project files copied from another checkout.
// Report their names without inspecting or echoing their values.
type ignoredProjectSetting struct{ file, key, fix string }

func ignoredSettingDetail(key string) string {
	return "ignored_project_user_only_setting; key=" + key
}

func projectSettingFix(key, file string) string {
	switch key {
	case "additional_directories":
		return "use gx workspace add to manage additional workspace directories"
	case profile.CredentialSource:
		return "use /provider to select a Google credential"
	case "permission_mode":
		return "use /permissions to select the profile default"
	case "permission":
		return "use /allowlist to manage permission rules"
	case "model", "models", "grok_model", "codex_model":
		return "use /model to select a model"
	case "prompt_history":
		return "use gx config set prompt_history.enabled true or false"
	case profile.SandboxTeam, profile.SandboxProject, "fast_mode", "provider", profile.AutoUpgrade, profile.UpdateChannel, profile.CompactSetting:
		return "set " + key + " with gx config set " + key + " <value>"
	case "enabledMcpjsonServers", "disabledMcpjsonServers", "enableAllProjectMcpServers":
		return "use gx mcp approve or gx mcp reject to manage workspace approvals"
	case "sound", "theme", "status_line", "shortcuts", "experimental", profile.RexResumeRule, profile.RexSessionRename, profile.SessionTitles, profile.SlashMenuCategories, profile.MessageBackground, profile.CollapseToolCalls, profile.UltrafastSetting, "effort", "workspaces", "context_limits", "tool_placement", "skill_symlink_authorities":
		return "move " + key + " from " + file + " to the profile settings.json"
	}
	return ""
}

func warnProjectSettings(prefix string) {
	raw, file, _ := profile.ProjectSettingsJSON(".")
	for key := range objectFields(raw) {
		if projectSettingFix(key, file) != "" {
			fmt.Fprintln(os.Stderr, prefix+" config project:", ignoredSettingDetail(key))
		}
	}
}

func settingDiagnostics(storage, cwd string, globalOnly, workspaceOnly, allWorkspaces bool) ([]unknownSetting, []ignoredProjectSetting) {
	var ignored []ignoredProjectSetting
	found := []unknownSetting{}
	limits := schemas.PropertyNames(false, "context_limits")
	check := func(name, prefix, file string, workspace *string, known []string) {
		if slices.Contains(known, name) {
			return
		}
		u := unknownSetting{Key: prefix + name, File: file, Workspace: workspace}
		if candidate := nearestName(name, known, 2); candidate != "" {
			s := prefix + candidate
			if prefix == "experimental." {
				s = candidate
			}
			u.Suggestion = &s
		}
		found = append(found, u)
	}
	scan := func(raw json.RawMessage, file string, workspace *string, names []string) {
		for key, value := range objectFields(raw) {
			check(key, "", file, workspace, names)
			if key == "experimental" && slices.Contains(names, key) {
				for sub := range objectFields(value) {
					check(sub, "experimental.", file, workspace, []string{"hooks", "monitor", "sandbox_execution", "workspace_capture"})
				}
			}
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
			scan(raw, file, nil, append(schemas.PropertyNames(false, ""), "experimental"))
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
		known := schemas.PropertyNames(true, "")
		for key := range objectFields(project) {
			if fix := projectSettingFix(key, name); fix != "" {
				ignored = append(ignored, ignoredProjectSetting{name, key, fix})
			} else {
				check(key, "", name, nil, known)
			}
		}
	}
	return found, ignored
}
