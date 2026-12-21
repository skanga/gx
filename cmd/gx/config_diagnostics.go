package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"gx/internal/gateway"
	"gx/internal/jsonwire"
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
		suggestion := *u.Suggestion
		if parent, _, ok := strings.Cut(u.Key, "."); ok {
			suggestion = parent + "." + suggestion
		}
		msg += " (did you mean " + suggestion + "?)"
	}
	return msg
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
		return "use gx login to select a credential"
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
	case profile.RetiredSkillMatch, profile.FirstCallToolChoice, "sound", "theme", "status_line", "shortcuts", "experimental", profile.RexResumeRule, profile.RexSessionRename, profile.SessionTitles, profile.SlashMenuCategories, profile.MessageBackground, profile.CollapseToolCalls, profile.UltrafastSetting, "effort", profile.CacheWarming, "providers", "workspaces", "context_limits", "tool_placement", "skill_symlink_authorities":
		return "move " + key + " from " + file + " to the profile settings.json"
	}
	return ""
}

func networkWarnings(proxyWarning string) ([]string, error) {
	var warnings []string
	if proxyWarning != "" {
		warnings = append(warnings, proxyWarning)
	}
	origin, err := applyGatewayOverride()
	if origin != "" {
		warnings = append(warnings, origin)
	}
	return warnings, err
}

// Apply the fallback once at CLI startup, before any catalog, credits or
// conversation requests. Subsequent instances inherit the resolved environment.
func applyGatewayOverride() (string, error) {
	warning := gateway.OriginWarning()
	if warning != "" {
		if err := os.Unsetenv("GX_GATEWAY_BASE_URL"); err != nil {
			return "", err
		}
	}
	return warning, nil
}

func warnSettings(prefix, storage string) {
	for _, issue := range settingsWarnings(storage) {
		fmt.Fprintln(os.Stderr, prefix, issue)
	}
}

func settingsWarnings(storage string) []string {
	var issues []string
	if profile.RetiredSkillSettingActive(storage, ".") {
		issues = append(issues, "config user: "+profile.RetiredSkillDiagnostic)
	}
	if issue := shortcutDiagnostic(storage); issue != "" {
		issues = append(issues, "config user: "+issue)
	}
	raw, file, _ := profile.ProjectSettingsJSON(".")
	for key := range jsonwire.ObjectFields(raw) {
		if projectSettingFix(key, file) != "" {
			issues = append(issues, "config project: "+ignoredSettingDetail(key))
		}
	}
	return issues
}

func settingDiagnostics(storage, cwd string, globalOnly, workspaceOnly, allWorkspaces bool) ([]unknownSetting, []ignoredProjectSetting) {
	var ignored []ignoredProjectSetting
	found := []unknownSetting{}
	children := map[string][]string{
		"experimental":   {"hooks", "monitor", "sandbox_execution", "workspace_capture"},
		"prompt_history": {"enabled"},
		"sound":          {"attention_required", "max", "turn_end"},
		"status_line":    {"context", "session", "workspace"},
	}
	check := func(name, prefix, file string, workspace *string, known []string) {
		if slices.Contains(known, name) {
			return
		}
		u := unknownSetting{Key: prefix + name, File: file, Workspace: workspace}
		if candidate := nearestName(name, known, 2); candidate != "" {
			u.Suggestion = &candidate
		}
		found = append(found, u)
	}
	// fx recognizes setting names independently of the layer where they occur.
	// The profile loader handles scope and value validation separately.
	names := append(schemas.PropertyNames(false, ""), schemas.PropertyNames(false, "workspace")...)
	names = append(names, schemas.PropertyNames(true, "")...)
	scan := func(raw json.RawMessage, file string, workspace *string) {
		for key, value := range jsonwire.ObjectFields(raw) {
			check(key, "", file, workspace, names)
			fields := children[key]
			if fields == nil {
				continue
			}
			for sub := range jsonwire.ObjectFields(value) {
				if key == "experimental" && (sub == "google" || sub == "mods") {
					continue
				}
				check(sub, key+".", file, workspace, fields)
			}
		}
	}
	file := configSettingsPath(storage)
	raw, _ := profile.StoredSettingsJSON(storage)
	if json.Valid(raw) {
		if !workspaceOnly {
			scan(raw, file, nil)
		}
		if !globalOnly {
			var layers struct{ Workspaces json.RawMessage }
			_ = json.Unmarshal(raw, &layers)
			root := repositoryRoot(cwd)
			if canonical, err := filepath.EvalSymlinks(root); err == nil {
				root = canonical
			}
			if !allWorkspaces {
				root = profile.WorkspaceKey(maps.Collect(jsonwire.ObjectFields(layers.Workspaces)), root)
			}
			for path, local := range jsonwire.ObjectFields(layers.Workspaces) {
				if allWorkspaces || path == root {
					scan(local, file, &path)
				}
			}
		}
	}
	if !globalOnly && !workspaceOnly {
		project, name, _ := profile.ProjectSettingsJSON(cwd)
		scan(project, name, nil)
		for key := range jsonwire.ObjectFields(project) {
			if fix := projectSettingFix(key, name); fix != "" {
				ignored = append(ignored, ignoredProjectSetting{name, key, fix})
			}
		}
	}
	return found, ignored
}

func shortcutDiagnostic(storage string) string {
	_, err := profile.Shortcuts(storage)
	var problem *profile.ShortcutProblem
	if errors.As(err, &problem) {
		return escapeTranscript(problem.Error(), false)
	}
	return ""
}

// Keep the saved spelling and order on display. Compare chords by identity,
// including when the key name itself is punctuation.
func shortcutConfigEntries(storage, chord, field string, effective bool) ([]configEntry, error) {
	read := profile.StoredSettingsJSON
	if effective {
		_, err := profile.Shortcuts(storage)
		var problem *profile.ShortcutProblem
		if errors.As(err, &problem) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		read = profile.SettingsJSON
	}
	raw, err := read(storage)
	if err != nil || raw == nil {
		return nil, err
	}
	var doc struct{ Shortcuts json.RawMessage }
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	var entries []configEntry
	add := func(key string, raw json.RawMessage) {
		var value any = raw
		if len(raw) > 0 && raw[0] == '"' {
			var text string
			if json.Unmarshal(raw, &text) == nil {
				value = text
			}
		}
		entries = append(entries, configEntry{Key: key, Value: value, Origin: "global", File: configSettingsPath(storage)})
	}
	for name, value := range jsonwire.ObjectFields(doc.Shortcuts) {
		if chord != "" && name != chord {
			canonical, err := profile.ShortcutChord(name)
			if err != nil || canonical != chord {
				continue
			}
		}
		key := "shortcuts." + name
		if len(value) > 0 && value[0] == '{' {
			for prop, val := range jsonwire.ObjectFields(value) {
				if field == "" || prop == field {
					add(key+"."+prop, val)
				}
			}
		} else if field == "" {
			add(key, value)
		}
	}
	return entries, nil
}
