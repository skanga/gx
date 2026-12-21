package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gx/internal/gateway"
	"gx/internal/jsonwire"
	"gx/internal/model"
	"gx/internal/profile"
	"gx/schemas"
	"maps"
	"slices"
)

const historyKey = "prompt_history.enabled"
const configUsage = "gx config [list|get <key>|set <key> <value>|unset <key>|schema [--project]] [--global|--workspace] [--show-origin] [--json]"

var experimentalConfigKeys = []string{profile.HooksSetting, profile.MonitorSetting, profile.SandboxExecution, profile.WorkspaceCaptureSetting}

func savedExperiment(key string) bool {
	return key == "experimental.mods" || key == "experimental.google"
}

// These settings are inspected through config and changed by their owning command.
var inspectedSettings = map[string]string{
	"$schema":                    "",
	profile.RetiredSkillMatch:    "gx manages it",
	"providers":                  "",
	"workspaces":                 "use gx workspace",
	profile.FirstCallToolChoice:  "",
	profile.CredentialSource:     "use gx login",
	"permission_mode":            "use /permissions in a session, or --permission-mode for one run",
	"permission":                 "use /permissions in a session",
	"additional_directories":     "use gx workspace",
	"enabledMcpjsonServers":      "use gx mcp approve or reject",
	"disabledMcpjsonServers":     "use gx mcp approve or reject",
	"enableAllProjectMcpServers": "use /trust in a session",
	"fast_mode_model_bound":      "gx manages it",
	"yolo_acknowledged":          "gx manages it",
}

func canonicalLaunchDirectory() (string, error) {
	cwd, err := os.Getwd()
	if err != nil {
		return "", err
	}
	return filepath.EvalSymlinks(cwd)
}

func storedConfigEntries(root, key string, global, workspace, effective bool, order configOrder) ([]configEntry, error) {
	read := profile.StoredSettingsJSON
	if effective && key != profile.RetiredSkillMatch {
		read = profile.SettingsJSON
	}
	raw, err := read(root)
	if err != nil || raw == nil {
		return nil, err
	}
	var layers struct{ Workspaces map[string]json.RawMessage }
	if err := json.Unmarshal(raw, &layers); err != nil {
		return nil, err
	}
	repo, err := canonicalLaunchDirectory()
	if err != nil {
		return nil, err
	}
	repo = profile.WorkspaceKey(layers.Workspaces, repo)
	var entries []configEntry
	for _, layer := range []struct {
		origin, workspace string
		raw               json.RawMessage
	}{{"global", "", raw}, {"workspace", repo, layers.Workspaces[repo]}} {
		if (global && layer.origin != "global") || (workspace && layer.origin != "workspace") {
			continue
		}
		var add func(string, json.RawMessage)
		add = func(name string, value json.RawMessage) {
			if key != "" && name != key && !strings.HasPrefix(key, name+".") && !strings.HasPrefix(name, key+".") {
				return
			}
			children := false
			for child, childValue := range jsonwire.ObjectFields(value) {
				children = true
				if name == "prompt_history" && child != "enabled" || name == "status_line" && !slices.Contains([]string{"context", "session", "workspace"}, child) {
					continue
				}
				add(name+"."+child, childValue)
			}
			if children || (key != "" && name != key && !strings.HasPrefix(name, key+".")) {
				return
			}
			var v any = value
			if len(value) > 0 && value[0] == '"' {
				var str string
				if json.Unmarshal(value, &str) == nil {
					v = str
				}
			}
			entries = append(entries, configEntry{Key: name, Value: v, Origin: layer.origin, Workspace: layer.workspace, File: configSettingsPath(root)})
		}
		var refusedKeys []string
		if !effective && profile.HasRetiredSkillMatch(layer.raw) {
			refusedKeys = configKeys(false)
		}
		for name, value := range jsonwire.ObjectFields(layer.raw) {
			if order != nil {
				order[configField{layer.origin, name}] = len(order)
			}
			if name == "$schema" || name == "workspaces" {
				continue
			}

			if name == "shortcuts" {
				continue
			}
			if slices.Contains(refusedKeys, name) {
				add(name, value)
				continue
			}
			switch name {
			case profile.AutoUpgrade, profile.RexResumeRule, profile.SandboxProject, profile.SandboxTeam, "theme", profile.UpdateChannel, "provider", "models", "model", "codex_model", "grok_model":
				add(name, value)
				continue
			}
			if _, ok := inspectedSettings[name]; (ok || profile.WorkspaceBoolPreference(name) || name == "status_line" || name == "prompt_history" || name == "tool_placement") && name != "permission_mode" && (key == "" || name == key || strings.HasPrefix(key, name+".")) {
				add(name, value)
			}
		}
	}
	return entries, nil
}

// Effective gets retain first-seen key order and label each value with the
// highest layer that supplied it. Missing fields follow in default order.
func effectiveFlagEntries(entries []configEntry, key string, values map[string]bool) []configEntry {
	keys := []string{"status_line.context", "status_line.session", "status_line.workspace"}
	if key == historyKey || key == "prompt_history" {
		keys = []string{historyKey}
	}
	order := make([]string, 0, len(keys))
	for _, e := range entries {
		if !slices.Contains(order, e.Key) {
			order = append(order, e.Key)
		}
	}

	for _, k := range keys {
		if (key == k || strings.HasPrefix(k, key+".")) && !slices.Contains(order, k) {
			order = append(order, k)
		}
	}
	result := make([]configEntry, 0, len(order))
	for _, k := range order {
		value := values[k]
		selected := configEntry{Key: k, Value: value, Origin: "default"}
		for _, e := range entries {
			if e.Key != k {
				continue
			}
			if !slices.Contains(keys, k) {
				selected = e
				continue
			}
			if v, ok := configBoolValue(e.Value); ok && v == value {
				selected = e
			}
		}
		result = append(result, selected)
	}
	return result
}

func configBoolValue(value any) (bool, bool) {
	switch raw := value.(type) {
	case bool:
		return raw, true
	case json.RawMessage:
		switch string(raw) {
		case "true":
			return true, true
		case "false":
			return false, true
		}
	}
	return false, false
}

func effectivePlacementEntries(key string, entries []configEntry, overrides map[string]string) []configEntry {
	order := make([]string, 0, len(entries))
	selected := map[string]configEntry{}
	for _, e := range entries {
		if _, seen := selected[e.Key]; !seen {
			order = append(order, e.Key)
		}
		name := strings.TrimPrefix(e.Key, "tool_placement.")
		if !profile.IsMovableTool(name) {
			selected[e.Key] = e
			continue
		}
		value, ok := overrides[name]
		if !ok {
			value = profile.DefaultPlacement(name)
		}
		if _, seen := selected[e.Key]; !seen {
			selected[e.Key] = configEntry{Key: e.Key, Value: value, Origin: "default"}
		}
		if text, ok := e.Value.(string); ok && text == value {
			selected[e.Key] = e
		}
	}
	for _, name := range profile.MovableTools() {
		full := "tool_placement." + name
		if key != "tool_placement" && key != full {
			continue
		}
		if _, seen := selected[full]; seen {
			continue
		}
		order = append(order, full)
		selected[full] = configEntry{Key: full, Value: profile.DefaultPlacement(name), Origin: "default"}
	}
	out := make([]configEntry, 0, len(order))
	for _, k := range order {
		out = append(out, selected[k])
	}
	return out
}

func configSettingsPath(root string) string {
	if os.Getenv("GX_HOME") != "" {
		return "$GX_HOME/settings.json"
	}
	path := filepath.Join(root, profile.SettingsFile)
	if home, err := os.UserHomeDir(); err == nil {
		if rel, err := filepath.Rel(home, path); err == nil && filepath.IsLocal(rel) {
			return "~/" + filepath.ToSlash(rel)
		}
	}
	return path
}

// Readers for individual preferences emit rows independently. Record each
// top-level field as we scan the files so listing can restore source order.
type configField struct{ origin, name string }
type configOrder map[configField]int

func (order configOrder) sort(entries []configEntry) {
	// Environment overrides follow fx's fixed order regardless of the
	// order in which the process inherited the variables.
	for i, name := range []string{"provider", "models", "ultrafast_mode", "review_model", "provider_order", "provider_strict", "permission_mode", "max_agent_steps", "auto_compact_percent", "theme", "sound", "auto_upgrade"} {
		order[configField{"env", name}] = i
	}
	layers := map[string]int{"project": 1, "global": 2, "workspace": 3, "env": 4}
	rank := func(e configEntry) int {
		name, _, _ := strings.Cut(e.Key, ".")
		if n, ok := order[configField{e.Origin, name}]; ok {
			return n
		}
		return len(order)
	}
	sort.SliceStable(entries, func(i, j int) bool {
		a, b := entries[i], entries[j]
		if layers[a.Origin] != layers[b.Origin] {
			return layers[a.Origin] < layers[b.Origin]
		}
		return rank(a) < rank(b)
	})
}

// Preserve the order and values from the settings file for scoped reads.
// Effective reads replace malformed switches with their boolean defaults.
func experimentalConfigEntries(root, key string, effective, global, workspace bool) ([]configEntry, error) {
	repo, err := canonicalLaunchDirectory()
	if err != nil {
		return nil, err
	}
	layers, err := profile.ExperimentalLayers(root, repo)
	if err != nil {
		return nil, err
	}
	var entries []configEntry
	resolved := make(map[string]configEntry)
	for _, layer := range layers {
		if global && layer.Origin != "global" || workspace && layer.Origin != "workspace" {
			continue
		}
		var add func(string, json.RawMessage)
		add = func(k string, raw json.RawMessage) {
			hasChildren := false
			for child, value := range jsonwire.ObjectFields(raw) {
				hasChildren = true
				add(k+"."+child, value)
			}
			if hasChildren {
				return
			}
			e := configEntry{Key: k, Value: raw, Origin: layer.Origin, Workspace: layer.Workspace, File: configSettingsPath(root)}
			if len(raw) > 0 && raw[0] == '"' {
				var text string
				if json.Unmarshal(raw, &text) == nil {
					e.Value = text
				}
			}
			entries = append(entries, e)
			if !effective {
				return
			}
			if !slices.Contains(experimentalConfigKeys, k) {
				resolved[k] = e
				return
			}
			if value, ok := layer.Flags[k]; ok {
				e.Value = value
				resolved[k] = e
			} else if _, set := resolved[k]; !set {
				resolved[k] = configEntry{Key: k, Value: false, Origin: "default"}
			}
		}
		empty := true
		for leaf, value := range jsonwire.ObjectFields(layer.Raw) {
			empty = false
			k := "experimental." + leaf
			if (key == "" || key == "experimental" || key == k) && (savedExperiment(k) || slices.Contains(experimentalConfigKeys, k)) {
				add(k, value)
			}
		}
		if empty && (key == "" || key == "experimental") {
			add("experimental", layer.Raw)
		}
	}
	if effective {
		seen := map[string]bool{}
		selected := entries[:0]
		for _, entry := range entries {
			if seen[entry.Key] {
				continue
			}
			seen[entry.Key] = true
			if e, ok := resolved[entry.Key]; ok {
				entry = e
			}
			selected = append(selected, entry)
		}
		entries = selected
		for _, k := range experimentalConfigKeys {
			if (key == "experimental" || key == k) && !seen[k] {
				entries = append(entries, configEntry{Key: k, Value: false, Origin: "default"})
			}
		}
	}
	return entries, nil
}

// When the selected connection has no usable model fx cannot construct
// runtime settings. Config inspection still exposes the recorded overrides.
func configModelUnavailable(root string) bool {
	name := profile.CanonicalProvider(strings.TrimSpace(os.Getenv("GX_PROVIDER")))
	if name == "" {
		selected, err := profile.SelectedProvider(root)
		if err != nil {
			return false
		}
		name = selected
	}
	switch name {
	case "", "gateway", "chat", "copilot", "anthropic":
		return false
	case "google":
		return !profile.ProfileExperimentEnabled(root, "google")
	case "codex", "grok":
	default:
		connections, _, release, err := profile.ProviderConnections(root)
		defer release()
		if err != nil || !slices.ContainsFunc(connections, func(c profile.ModProvider) bool { return c.Name == name }) {
			return true
		}
	}
	if model.ValidModelID(strings.TrimSpace(os.Getenv("GX_MODEL"))) {
		return false
	}
	id, err := profile.Model(root, name)
	return err == nil && id == ""
}

// Keep the last occurrence of each matching field in source order.
func lastConfigEntries(entries []configEntry) []configEntry {
	last := map[string]int{}
	for i, e := range entries {
		last[e.Key] = i
	}
	selected := entries[:0]
	for i, e := range entries {
		if last[e.Key] == i {
			selected = append(selected, e)
		}
	}
	return selected
}

func configCommand(root string, args []string, out io.Writer) error {
	var words []string
	var positional bool
	var unknownFlag string
	var asJSON, origin, global, workspace, project bool
	for _, arg := range args {
		if positional {
			words = append(words, arg)
			continue
		}
		switch arg {
		case "--":
			positional = true
		case "--project":
			project = true
		case "--json":
			asJSON = true
		case "--global":
			global, workspace = true, false
		case "--workspace":
			global, workspace = false, true
		case "--show-origin":
			origin = true
		case "-h", "--help":
			_, err := fmt.Fprintln(out, `gx config

Show and change gx settings

Usage:
  `+configUsage+`

Commands:
  list               List values from settings files (default)
  get <key>          Show the effective value of a setting
  set <key> <value>  Save a preference
  unset <key>        Remove a preference
  schema             Print the profile settings JSON Schema

Options:
  --global       Show profile settings
  --workspace    Show saved overrides for the current workspace
  --show-origin  Start each output line with the source of the value
  --json         Print machine-readable output
  --project      With schema, print the project schema for .gx.json

Keys are dotted, as in status_line.context. Use gx config get experimental to see the experimental switches. Set experimental.workspace_capture in the profile settings.json. Model, permission, and account settings have their own commands.`)
			return err
		default:
			// Only long options and -h are flags. A setting may accept
			// a leading dash, for example in a provider's effort name.
			if strings.HasPrefix(arg, "--") {
				if unknownFlag == "" {
					unknownFlag = arg
				}
			} else {
				words = append(words, arg)
			}
		}
	}
	if len(words) == 0 {
		words = []string{"list"}
	}
	fail := func(code, msg string) error {
		if asJSON {
			if err := json.NewEncoder(out).Encode(map[string]string{"kind": "config", "error": msg, "code": code}); err != nil {
				return err
			}
		}
		if code == "ConfigKeyNotSet" {
			return errReported
		}
		var failure error = &usageError{msg}
		if !asJSON {
			fmt.Fprintln(os.Stderr, "gx config:", msg)
			switch code {
			case "InvalidConfigArgs", "UnknownConfigSetting", "WorkspaceConfigWrite":
				fmt.Fprintln(os.Stderr, "usage:", configUsage)
			}
		}
		return errors.Join(failure, errReported)
	}
	if unknownFlag != "" {
		return fail("InvalidConfigArgs", "unknown flag "+unknownFlag)
	}
	op := words[0]
	var invalid string
	switch {
	case len(words) > 3:
		invalid = "takes at most a command, a key, and a value; quote a value with spaces"
	case !slices.Contains([]string{"list", "get", "set", "unset", "schema"}, op):
		invalid = "the first word is list, get, set, unset, or schema"
	case project && op != "schema":
		invalid = "--project goes with gx config schema"
	case op == "get" || op == "unset":
		if len(words) == 1 {
			invalid = "get and unset need a key, as in gx config get fast_mode"
		} else if len(words) > 2 {
			invalid = "get and unset take one key"
		}
	case op == "set":
		if len(words) != 3 {
			invalid = "set needs a key and a value, as in gx config set fast_mode true"
		}
	case op == "list" || op == "schema":
		if len(words) != 1 {
			invalid = "list and schema take no key"
		}
	}
	if invalid == "" && len(words) > 1 && words[1] == "" {
		invalid = "the key is empty"
	}
	if invalid == "" && op == "schema" && (asJSON || origin || global || workspace) {
		invalid = "schema takes only --project"
	}
	if invalid != "" {
		return fail("InvalidConfigArgs", invalid)
	}
	if op == "schema" {
		return schemas.Write(out, project)
	}
	if root == "" {
		if op == "set" || op == "unset" {
			return homeFailure(out, asJSON, "config")
		}
		dir, cleanup, err := temporaryProfile()
		if err != nil {
			return err
		}
		defer cleanup()
		root = dir
	}
	experimentalKey := len(words) > 1 && (words[1] == "experimental" || savedExperiment(words[1]) || slices.Contains(experimentalConfigKeys, words[1]))
	modelKey := len(words) > 1 && (slices.Contains([]string{"models", "model", "grok_model", "codex_model"}, words[1]) || strings.HasPrefix(words[1], "models."))
	limitKey := len(words) > 1 && (words[1] == "context_limits" || strings.HasPrefix(words[1], "context_limits."))
	shortcutKey := len(words) > 1 && (words[1] == "shortcuts" || strings.HasPrefix(words[1], "shortcuts."))
	var chord, field string
	if shortcutKey && words[1] != "shortcuts" {
		raw := strings.TrimPrefix(words[1], "shortcuts.")
		var err error
		chord, err = profile.ShortcutChord(raw)
		if err != nil && op == "get" {
			if i := strings.LastIndexByte(raw, '.'); i > 0 {
				chord, err = profile.ShortcutChord(raw[:i])
				field = raw[i+1:]
			}
		}
		if raw == "" && op == "get" {
			return fail("ConfigKeyNotSet", words[1]+" isn't set")
		}
		if err != nil {
			if op == "set" && raw != "" {
				if !errors.Is(err, profile.ErrInvalidChord) {
					return fail("RefusedConfigSetting", fmt.Sprintf("can't change %s with gx config; %s", words[1], err))
				}
				return fail("InvalidConfigValue", fmt.Sprintf("invalid value for %s: %s (use a key chord such as ctrl+1 or alt+m)", words[1], escapeTranscript(words[2], false)))
			}
			chord, field = raw, ""
		}
	}
	routingKey := len(words) > 1 && (words[1] == "provider_order" || words[1] == "provider_strict")
	soundKey := len(words) > 1 && slices.Contains([]string{"sound", "sound.turn_end", "sound.attention_required", "sound.max"}, words[1])
	statusKey := len(words) > 1 && slices.Contains([]string{"status_line", "status_line.context", "status_line.session", "status_line.workspace"}, words[1])
	placementKey := len(words) > 1 && (words[1] == "tool_placement" || strings.HasPrefix(words[1], "tool_placement."))
	key := ""
	if len(words) > 1 {
		key = words[1]
	}
	head, _, _ := strings.Cut(key, ".")
	owner, inspected := inspectedSettings[head]
	if head == "$schema" && key != head {
		inspected = false
	}
	if len(words) > 1 && key != "prompt_history" && !inspected && !sandboxKey(words[1]) && !modelKey && !routingKey && !limitKey && !shortcutKey && !statusKey && !soundKey && !placementKey && words[1] != "skill_symlink_authorities" && words[1] != "provider" && words[1] != profile.ReviewModelSetting && words[1] != profile.UpdateChannel && words[1] != "theme" && words[1] != "effort" && !experimentalKey && words[1] != profile.CacheWarming && words[1] != profile.AutoUpgrade && words[1] != profile.RexResumeRule && words[1] != profile.RexSessionRename && words[1] != profile.SessionTitles && words[1] != profile.MessageBackground && words[1] != profile.SlashMenuCategories && words[1] != profile.CollapseToolCalls && words[1] != profile.UltrafastSetting && settingFile(words[1]) == "" {
		msg := "unknown setting"
		if !asJSON {
			known := configKeys(false)
			msg = unknownName("setting", words[1], nearestName(words[1], known, 2)).Error()
		}
		return fail("UnknownConfigSetting", msg)
	}
	if op == "list" || op == "get" {
		malformed, file, err := profile.InspectSettings(root, ".", !global && !workspace)
		if err != nil {
			if file == "" {
				file = configSettingsPath(root)
			}
			var failure *profile.SettingsReadError
			if !errors.As(err, &failure) {
				return err
			}
			message := file + " " + failure.Reason
			if asJSON {
				if err := json.NewEncoder(out).Encode(map[string]string{"kind": "config", "error": message, "code": failure.Code}); err != nil {
					return err
				}
			} else {
				fmt.Fprintln(os.Stderr, "gx config:", message)
			}
			return errReported
		}
		if op == "get" && !global && !workspace && !asJSON {
			for _, layer := range malformed {
				fmt.Fprintln(os.Stderr, "gx: config "+layer+": malformed_settings")
			}
			warnSettings("gx:", root)
		}
	}
	if op == "list" || op == "get" {
		var rawLookup string
		if op == "get" && !global && !workspace && configModelUnavailable(root) {
			rawLookup = key
			op, key = "list", ""
		}
		entries := []configEntry{}
		var order configOrder
		if op == "list" {
			order = make(configOrder)
		}
		launchPreference := sandboxKey(key) || key == profile.AutoUpgrade || key == profile.RexResumeRule
		if key == "" || launchPreference || global || workspace || inspected || modelKey || key == "provider" || key == "theme" || key == profile.UpdateChannel || placementKey || statusKey || key == "prompt_history" || key == historyKey || profile.WorkspaceBoolPreference(key) {
			rawEntries, err := storedConfigEntries(root, key, global, workspace, op == "get" && !global && !workspace, order)
			if err != nil {
				return err
			}
			if profile.WorkspaceBoolPreference(key) && !global && !workspace {
				rawEntries = slices.DeleteFunc(rawEntries, func(e configEntry) bool {
					raw, ok := e.Value.(json.RawMessage)
					return !ok || e.Key != key || (string(raw) != "true" && string(raw) != "false")
				})
			}
			entries = append(entries, rawEntries...)
		}
		if key == "" || key == "permission_mode" {
			dir, err := canonicalLaunchDirectory()
			if err != nil {
				return err
			}
			layers, err := profile.PermissionModeSettings(root, dir)
			if err != nil {
				return err
			}
			effective := op == "get" && !global && !workspace
			if effective {
				entries = append(entries, configEntry{Key: key, Value: "auto", Origin: "default"})
			}
			for _, layer := range layers {
				if global && layer.Origin != "global" || workspace && layer.Origin != "workspace" {
					continue
				}
				var value any = layer.Raw
				if effective {
					if layer.Mode() == "" {
						continue
					}
					value = layer.Mode()
				} else {
					var raw string
					if len(layer.Raw) > 0 && layer.Raw[0] == '"' && json.Unmarshal(layer.Raw, &raw) == nil {
						value = raw
					}
				}
				file := layer.File
				if filepath.Base(file) == profile.SettingsFile {
					file = configSettingsPath(root)
				}
				entries = append(entries, configEntry{Key: "permission_mode", Value: value, Origin: layer.Origin, Workspace: layer.Workspace, File: file})
			}
			if mode, env := permissionModeEnvironment(); !global && !workspace && profile.ValidMode(mode) {
				entries = append(entries, configEntry{Key: "permission_mode", Value: mode, Origin: "env", Variable: env})
			}
		}
		if key == "" || routingKey {
			layers, err := profile.RoutingLayers(root, ".", global, workspace)
			if err != nil {
				return err
			}
			for _, layer := range layers {
				entry := configEntry{Origin: layer.Origin, File: layer.File, Workspace: layer.Workspace}
				if filepath.Base(entry.File) == profile.SettingsFile {
					entry.File = configSettingsPath(root)
				}
				raw := layer.Settings
				if op == "list" || global || workspace {
					if (key == "" || key == "provider_order") && raw.ProviderOrder != nil {
						entry.Key, entry.Value = "provider_order", raw.ProviderOrder
						entries = append(entries, entry)
					}
					if (key == "" || key == "provider_strict") && raw.ProviderStrict != nil {
						entry.Key, entry.Value = "provider_strict", raw.ProviderStrict
						entries = append(entries, entry)
					}
				} else {
					r := raw.Effective()
					if key == "provider_order" && r.Order != nil {
						entry.Key, entry.Value = key, r.Order
						entries = append(entries, entry)
					}
					if key == "provider_strict" && r.Strict != nil {
						entry.Key, entry.Value = key, *r.Strict
						entries = append(entries, entry)
					}
				}
			}
			if !global && !workspace {
				env := profile.RoutingEnvironment()
				if (key == "" || key == "provider_order") && env.Order != nil {
					entries = append(entries, configEntry{Key: "provider_order", Value: env.Order, Origin: "env", Variable: "GX_PROVIDER_ORDER"})
				}
				if (key == "" || key == "provider_strict") && env.Strict != nil {
					entries = append(entries, configEntry{Key: "provider_strict", Value: *env.Strict, Origin: "env", Variable: "GX_PROVIDER_STRICT"})
				}
				if op == "get" && key == "provider_order" && (len(entries) == 0 || len(entries[len(entries)-1].Value.([]string)) == 0) {
					return fail("ConfigKeyNotSet", key+" isn't set")
				}
			}
		}
		if op == "get" && !global && !workspace {
			switch key {
			case profile.AutoUpgrade, profile.RexResumeRule, profile.SandboxTeam, profile.SandboxProject:
				repo, err := canonicalLaunchDirectory()
				if err != nil {
					return err
				}
				prefs, err := profile.ReadLaunchPreferences(root, repo)
				if err != nil {
					return err
				}
				pref, set := prefs[key]
				entry := configEntry{Key: key, Value: true, Origin: "default"}
				if set {
					origin := "global"
					if pref.Workspace != "" {
						origin = "workspace"
					}
					entry = configEntry{Key: key, Value: pref.Value, Origin: origin, Workspace: pref.Workspace, File: configSettingsPath(root)}
					if key == profile.AutoUpgrade && pref.Value == false && profile.AutoUpgradeDisabledByEnv() {
						entry = configEntry{Key: key, Value: false, Origin: "env", Variable: "GX_AUTO_UPGRADE"}
					}
				}
				if !set && sandboxKey(key) {
					entries = slices.DeleteFunc(entries, func(e configEntry) bool { return e.Key == key })
				} else {
					entries = append(entries, entry)
				}
			case "theme":
				entries = slices.DeleteFunc(entries, func(e configEntry) bool {
					name, ok := e.Value.(string)
					return e.Key != key || !ok || name == ""
				})
			case profile.UpdateChannel:
				stored := entries
				entries = nil
				for _, entry := range stored {
					if entry.Origin != "global" || entry.Key != key {
						continue
					}
					raw, _ := entry.Value.(string)
					channel, err := profile.ParseUpdateChannel(raw)
					if err != nil {
						continue
					}
					if raw != channel {
						entry = configEntry{Key: key, Value: channel, Origin: "default"}
					}
					entries = append(entries, entry)
				}
			}
		}
		if env := os.Getenv("GX_THEME"); !global && !workspace && (key == "" || key == "theme") && env != "" {
			entries = append(entries, configEntry{Key: "theme", Value: env, Origin: "env", Variable: "GX_THEME"})
		}
		if !workspace && (key == "" || shortcutKey) {
			rows, err := shortcutConfigEntries(root, chord, field, op == "get" && !global)
			if err != nil {
				return err
			}
			entries = append(entries, rows...)
		}
		if !global && !workspace && (key == "" || key == "context" || profile.NumericSetting(key)) {
			settings, file, err := profile.ProjectSettingsJSON(".")
			if err != nil {
				return fail("InvalidProjectConfig", err.Error())
			}
			valid := op == "list" || profile.ValidProjectAgentSettings(maps.Collect(jsonwire.ObjectFields(settings)))
			for k, value := range jsonwire.ObjectFields(settings) {
				if order != nil {
					order[configField{"project", k}] = len(order)
				}
				if key != "" && key != k {
					continue
				}
				switch k {
				case "context", profile.StepSetting, profile.ToolBytesSetting:
					entries = appendAgentConfigEntry(entries, configEntry{Key: k, Origin: "project", File: file}, value, valid)
				}
			}
		}
		if key == "" || experimentalKey {
			flags, err := experimentalConfigEntries(root, key, op == "get" && !global && !workspace, global, workspace)
			if err != nil {
				return err
			}
			entries = append(entries, flags...)
		}
		if op == "list" && !global && !workspace && profile.AutoUpgradeDisabledByEnv() {
			entries = append(entries, configEntry{Key: profile.AutoUpgrade, Value: false, Origin: "env", Variable: "GX_AUTO_UPGRADE"})
		}
		if !workspace && (key == "" || key == historyKey || key == "prompt_history") {
			name := settingFile(historyKey)
			value, set, err := profile.BoolSetting(root, name)
			if err != nil {
				return err
			}
			if set && !slices.ContainsFunc(entries, func(e configEntry) bool { return e.Key == historyKey && e.Origin == "global" }) {
				entry := configEntry{historyKey, value, "global", filepath.Join(root, name), "", ""}
				entries = append([]configEntry{entry}, entries...)
			}
		}
		envProvider := profile.CanonicalProvider(strings.TrimSpace(os.Getenv("GX_PROVIDER")))
		if !workspace && (key == "" || key == "provider") {
			hasProvider := func(e configEntry) bool { return e.Key == "provider" || strings.HasPrefix(e.Key, "provider.") }
			if !slices.ContainsFunc(entries, func(e configEntry) bool { return e.Origin == "global" && hasProvider(e) }) {
				selected, err := profile.LegacyProvider(root)
				if err != nil {
					return err
				}
				if selected != "" {
					entry := configEntry{"provider", selected, "global", filepath.Join(root, profile.ModelsFile), "", ""}
					entries = append([]configEntry{entry}, entries...)
				} else if key == "provider" && envProvider == "" && !global && !slices.ContainsFunc(entries, hasProvider) {
					entries = append(entries, configEntry{"provider", defaultProvider(os.Getenv("GX_BASE_URL")), "default", "", "", ""})
				}
			}
		}
		if !global && !workspace && (key == "" || key == "provider" || modelKey) {
			selected := envProvider
			if profile.ValidProviderName(selected) {
				if key == "" || key == "provider" {
					entries = append(entries, configEntry{Key: "provider", Value: selected, Origin: "env", Variable: "GX_PROVIDER"})
				}
			} else {
				selected = ""
			}
			id := strings.Trim(os.Getenv("GX_MODEL"), " \t\r\n")
			if model.ValidModelID(id) && key != "provider" {
				if selected == "" {
					selected, _ = profile.SelectedProvider(root)
					if selected == "" {
						selected = defaultProvider(os.Getenv("GX_BASE_URL"))
					}
				}
				full := "models." + selected
				if key == "" || key == "models" || key == full {
					entries = append(entries, configEntry{Key: full, Value: id, Origin: "env", Variable: "GX_MODEL"})
				}
			}
		}
		if key == "" || key == "context" || key == "fast_mode" || profile.NumericSetting(key) {
			repo, err := canonicalLaunchDirectory()
			if err != nil {
				return err
			}
			agentSettings, err := profile.AgentSettingEntries(root, repo, key, op == "get" && !workspace && !global)
			if err != nil {
				return err
			}
			for _, l := range agentSettings {
				if global && l.Origin != "global" || workspace && l.Origin != "workspace" {
					continue
				}
				file := configSettingsPath(root)
				if l.File != profile.SettingsFile {
					file = filepath.Join(root, l.File)
				}
				entries = appendAgentConfigEntry(entries, configEntry{Key: l.Key, Origin: l.Origin, File: file, Workspace: l.Workspace}, l.Raw, l.Valid || op == "list" || global || workspace)
			}
		}
		for _, k := range []string{profile.StepSetting, profile.CompactSetting} {
			if workspace || (key != "" && key != k) {
				continue
			}
			if name := profile.LimitEnv(k); name != "" && !global {
				if v, ok := profile.ParseLimit(k, strings.TrimSpace(os.Getenv(name))); ok {
					entries = append(entries, configEntry{k, v, "env", "", name, ""})
				}
			}
		}
		effectiveChoice := key == profile.FirstCallToolChoice && !global && !workspace
		if effectiveChoice {
			entries = []configEntry{{Key: key, Value: "auto", Origin: "default"}}
		}
		if effectiveChoice || key == "" || key == profile.ReviewModelSetting || key == "effort" || key == profile.UltrafastSetting || soundKey || limitKey || key == "skill_symlink_authorities" {
			repo, err := canonicalLaunchDirectory()
			if err != nil {
				return err
			}
			effective := op == "get" && !global && !workspace
			layers, err := profile.StoredSettingsLayers(root, repo)
			if err != nil {
				return err
			}
			for _, layer := range layers {
				if (global && layer.Origin != "global") || (workspace && layer.Origin != "workspace") {
					continue
				}
				if effective && layer.Diagnostic != "" {
					if !asJSON {
						fmt.Fprintln(os.Stderr, "gx:", layer.Diagnostic)
					}
					if !limitKey && !soundKey && key != "skill_symlink_authorities" {
						continue
					}
				}
				entry := configEntry{Origin: layer.Origin, File: configSettingsPath(root)}
				if layer.Origin == "workspace" {
					entry.Workspace = repo
				}
				if effectiveChoice {
					if choice := profile.ParseFirstToolChoice(layer.FirstToolChoice); choice != "" {
						if choice == layer.FirstToolChoice {
							entry.Key, entry.Value, entry.File = key, choice, configSettingsPath(root)
							entries[0] = entry
						} else {
							entries[0] = configEntry{Key: key, Value: choice, Origin: "default"}
						}
					}
					continue
				}
				if (key == "" || key == profile.ReviewModelSetting) && layer.ReviewModel != nil {
					review := entry
					review.Key, review.Value, review.File = profile.ReviewModelSetting, layer.ReviewModel, configSettingsPath(root)
					var saved string
					if json.Unmarshal(layer.ReviewModel, &saved) == nil && string(layer.ReviewModel) != "null" {
						review.Value = saved
					}
					if op == "list" || global || workspace {
						entries = append(entries, review)
					} else if id := layer.Reviewer(); id != "" {
						if saved != id {
							review = configEntry{Key: review.Key, Value: id, Origin: "default"}
						}
						entries = append(entries, review)
					}
				}
				if (key == "" || key == profile.UltrafastSetting) && layer.Ultrafast != nil {
					entry.Key, entry.Value = profile.UltrafastSetting, layer.Ultrafast
					entries = append(entries, entry)
				}
				if layer.SoundValue != nil && (key == "" || key == "sound") {
					entry.Key, entry.Value = "sound", layer.SoundValue
					entries = append(entries, entry)
				}
				if layer.LimitValue != nil && (key == "" || key == "context_limits") {
					entry.Key, entry.Value = "context_limits", layer.LimitValue
					entries = append(entries, entry)
				}
				for _, k := range layer.SoundKeys {
					full := "sound." + k
					if key == "" || key == "sound" || key == full {
						soundEntry := entry
						soundEntry.Key, soundEntry.Value = full, layer.Sound[k]
						if effective && layer.Diagnostic != "" {
							if slices.ContainsFunc(entries, func(e configEntry) bool { return e.Key == full }) {
								continue
							}
							soundEntry = configEntry{Key: full, Value: profile.DefaultSound().Fields()[k], Origin: "default"}
						}
						entries = append(entries, soundEntry)
					}
				}
				if (layer.EffortReset || layer.Effort != "") && (key == "" || key == "effort") {
					entry.Key, entry.Value = "effort", layer.Effort
					if layer.EffortReset {
						if op == "get" && !global && !workspace {
							entry = configEntry{Key: "effort", Value: "auto", Origin: "default"}
						} else {
							entry.Value = json.RawMessage("null")
						}
					}
					entries = append(entries, entry)
				}
				if layer.InvalidAuthorities != nil {
					if key == "" || key == "skill_symlink_authorities" {
						entry.Key, entry.Value = "skill_symlink_authorities", layer.InvalidAuthorities
						entries = append(entries, entry)
					}
				} else if layer.Authorities != nil && (key == "" || key == "skill_symlink_authorities") {
					entry.Key, entry.Value = "skill_symlink_authorities", layer.Authorities
					entries = append(entries, entry)
				}
				keys := make([]string, 0, len(layer.Limits))
				for name := range layer.Limits {
					keys = append(keys, name)
				}
				sort.Strings(keys)
				for _, name := range keys {
					full := "context_limits." + name
					if key != "" && key != "context_limits" && key != full {
						continue
					}
					entry.Key, entry.Value = full, layer.Limits[name]
					entries = append(entries, entry)
				}
			}
		}
		if !global && !workspace && (key == "" || key == profile.UltrafastSetting) {
			// A malformed override is ignored during configuration inspection.
			if enabled, err := launchUltrafast(nil); err == nil && enabled != nil {
				entries = append(entries, configEntry{Key: profile.UltrafastSetting, Value: *enabled, Origin: "env", Variable: "GX_ULTRAFAST"})
			}
		}
		if !global && !workspace && (key == "" || key == profile.ReviewModelSetting) {
			if id := profile.ReviewModelID(os.Getenv("GX_REVIEW_MODEL")); id != "" {
				entries = append(entries, configEntry{Key: profile.ReviewModelSetting, Value: id, Origin: "env", Variable: "GX_REVIEW_MODEL"})
			}
		}
		if !global && !workspace && (key == "" || soundKey) {
			if flags, ok := profile.SoundEnvironment(); ok {
				values := flags.Fields()
				for _, k := range []string{"turn_end", "attention_required", "max"} {
					full := "sound." + k
					if key == "" || key == "sound" || key == full {
						entries = append(entries, configEntry{Key: full, Value: values[k], Origin: "env", Variable: "GX_SOUND"})
					}
				}
			}
		}
		if op == "get" && !global && !workspace && (statusKey || key == historyKey || key == "prompt_history") {
			repo, err := canonicalLaunchDirectory()
			if err != nil {
				return err
			}
			values, malformed, err := profile.ProfileFlags(root, repo)
			if err != nil {
				return err
			}
			if !asJSON {
				for _, layer := range malformed {
					fmt.Fprintln(os.Stderr, "gx: config "+layer+": malformed_settings")
				}
			}
			entries = effectiveFlagEntries(entries, key, values)
		}
		if op == "get" && soundKey && !global && !workspace {
			defaults := profile.DefaultSound().Fields()
			for _, k := range slices.Sorted(maps.Keys(defaults)) {
				full := "sound." + k
				if (key == "sound" || key == full) && !slices.ContainsFunc(entries, func(e configEntry) bool { return e.Key == full }) {
					entries = append(entries, configEntry{Key: full, Value: defaults[k], Origin: "default"})
				}
			}
		}
		if op == "get" && placementKey && !global && !workspace {
			dir, err := canonicalLaunchDirectory()
			if err != nil {
				return err
			}
			values, malformed, err := profile.ResolveToolPlacement(root, dir)
			if err != nil {
				return err
			}
			if !asJSON {
				for range malformed {
					fmt.Fprintln(os.Stderr, "gx:", profile.PlacementDiagnostic())
				}
			}
			entries = effectivePlacementEntries(key, entries, values)
		}
		agentSetting := key == "context" || key == "fast_mode" || profile.NumericSetting(key)
		if op == "get" {
			if len(entries) == 0 || agentSetting && !global && !workspace && !slices.ContainsFunc(entries, func(e configEntry) bool { return e.Key == key }) {
				if key == "provider" || key == "theme" || inspected || savedExperiment(key) || workspace || global || key == profile.ReviewModelSetting || sandboxKey(key) || modelKey || key == "sound" || key == "status_line" || shortcutKey || limitKey || placementKey || key == "skill_symlink_authorities" {
					return fail("ConfigKeyNotSet", key+" isn't set")
				}
				var v any = key != "provider_strict" && key != "fast_mode" && key != profile.UltrafastSetting && profile.DefaultJSONBool(key) && !statusKey
				if key == profile.UpdateChannel {
					v = buildChannel
				}
				if key == "effort" {
					v = "auto"
				}
				if key == profile.StepSetting {
					v = 0
				} else if key == profile.ToolBytesSetting {
					v = profile.DefaultToolBytes
				} else if key == profile.CompactSetting {
					v = profile.DefaultCompactPercent
				}
				entries = append(entries, configEntry{key, v, "default", "", "", ""})
			}
			if soundKey || inspected && head != "providers" || agentSetting || launchPreference || key == "provider" || modelKey {
				positions := make(map[string]int)
				unique := entries[:0]
				for _, e := range entries {
					if i, ok := positions[e.Key]; ok {
						unique[i] = e
					} else {
						positions[e.Key] = len(unique)
						unique = append(unique, e)
					}
				}
				entries = unique
			} else if head == "providers" || shortcutKey || key == "prompt_history" || experimentalKey || key == "shortcuts" || key == "status_line" || key == "context_limits" || placementKey {
				entries = lastConfigEntries(entries)
			} else {
				entries = entries[len(entries)-1:]
			}
		}
		unknown := []unknownSetting{}
		if rawLookup != "" {
			order.sort(entries)
			op, key = "get", rawLookup
			// shortcutConfigEntries already matched canonical chords and kept
			// their original spelling for display.
			entries = slices.DeleteFunc(entries, func(e configEntry) bool {
				if shortcutKey {
					return !strings.HasPrefix(e.Key, "shortcuts.")
				}
				return e.Key != key && !strings.HasPrefix(e.Key, key+".")
			})
			entries = lastConfigEntries(entries)
			if len(entries) == 0 {
				return fail("ConfigKeyNotSet", key+" isn't set")
			}
		} else if op == "list" {
			cwd, err := os.Getwd()
			if err != nil {
				return err
			}
			unknown, _ = settingDiagnostics(root, cwd, global, workspace, false)
			order.sort(entries)
		}
		if asJSON {
			return json.NewEncoder(out).Encode(map[string]any{"kind": "config", "entries": entries, "unknown": unknown})
		}
		for _, issue := range unknown {
			fmt.Fprintln(os.Stderr, "gx config:", issue)
		}
		for _, e := range entries {
			var line strings.Builder
			if origin {
				source := e.Origin
				if e.Variable != "" {
					source = "env:" + e.Variable
				}
				if e.Workspace != "" {
					source = "workspace:" + e.Workspace
				} else if e.File != "" {
					source = "file:" + e.File
				}
				fmt.Fprintf(&line, "%s\t", source)
			}
			if op == "list" || agentSetting && (len(entries) > 1 || e.Key != key) || shortcutKey && len(entries) > 1 || key == "prompt_history" || (inspected && e.Key != key) || key == "experimental" || key == "models" || key == "shortcuts" || key == "sound" || key == "status_line" || (key == "context_limits" || placementKey) && (len(entries) > 1 || e.Key != key) {
				fmt.Fprintf(&line, "%s=", e.Key)
			}
			display := fmt.Sprint(e.Value)
			switch values := e.Value.(type) {
			case json.RawMessage:
				var text string
				if len(values) > 0 && values[0] == '"' && json.Unmarshal(values, &text) == nil {
					display = escapeTranscript(text, false)
				} else {
					raw, err := json.Marshal(values)
					if err != nil {
						return err
					}
					display = string(raw)
				}
			case []string, map[string]any:
				raw, err := json.Marshal(values)
				if err != nil {
					return err
				}
				display = string(raw)
			}
			if _, err := fmt.Fprintln(out, line.String()+display); err != nil {
				return err
			}
		}
		return nil
	}
	name := settingFile(key)
	file := filepath.Join(root, name)
	if origin {
		message := "--show-origin goes with list and get"
		return fail("InvalidConfigArgs", message)
	}
	if workspace {
		return fail("WorkspaceConfigWrite", "preferences apply to every workspace, so set and unset don't take --workspace")
	}
	if inspected && owner == "" {
		owner = "edit " + configSettingsPath(root)
	}
	if inspected {
		return fail("RefusedConfigSetting", "can't change "+key+" with gx config; "+owner)
	}
	if key == "experimental" {
		return fail("RefusedConfigSetting", "can't change experimental with gx config; set experimental.hooks, experimental.monitor, or experimental.sandbox_execution")
	}
	if key == profile.ReviewModelSetting {
		return fail("RefusedConfigSetting", "can't change "+key+" with gx config; edit "+configSettingsPath(root)+", or set GX_REVIEW_MODEL for one run")
	}
	if key == profile.WorkspaceCaptureSetting {
		file := configSettingsPath(root)
		return fail("RefusedConfigSetting", "can't change "+key+" with gx config; edit "+file)
	}
	if key == "provider_order" {
		return fail("RefusedConfigSetting", "can't change provider_order with gx config; use --provider-order for one run, or edit "+configSettingsPath(root))
	}
	if key == "skill_symlink_authorities" {
		return fail("RefusedConfigSetting", "can't change "+key+" with gx config; edit "+configSettingsPath(root))
	}
	if limitKey {
		return fail("RefusedConfigSetting", "can't change "+key+" with gx config; use --context-limit for one run, or edit "+configSettingsPath(root))
	}
	if key == "sound" {
		return fail("RefusedConfigSetting", "can't change sound with gx config; set sound.attention_required, sound.max, or sound.turn_end")
	}
	if key == "prompt_history" {
		return fail("RefusedConfigSetting", "can't change prompt_history with gx config; set prompt_history.enabled")
	}
	if key == "status_line" {
		return fail("RefusedConfigSetting", "can't change status_line with gx config; set status_line.context, status_line.session, or status_line.workspace")
	}
	if modelKey {
		return fail("RefusedConfigSetting", "can't change "+key+" with gx config; use /model in a session")
	}
	if key == "provider" {
		return fail("RefusedConfigSetting", "can't change provider with gx config; use gx provider <name>")
	}
	var value any
	var changed bool
	var err error
	if shortcutKey {
		if chord == "" {
			return fail("RefusedConfigSetting", "can't change "+key+" with gx config; set shortcuts.<chord> to a command such as /fast or a model preset, or unset it")
		}
		if op == "set" {
			value = words[2]
			invalidShortcut := func() error {
				return fail("InvalidConfigValue", fmt.Sprintf(`invalid value for %s: %s (use a gx command line such as "/fast", or a model preset {"provider","model","effort","fast_mode"})`, key, escapeTranscript(words[2], false)))
			}
			if strings.HasPrefix(strings.TrimSpace(words[2]), "{") {
				raw := []byte(words[2])
				if !jsonwire.Valid(raw) || !jsonwire.ValidWithinDepth(words[2], 1) || json.Unmarshal(raw, &value) != nil {
					return invalidShortcut()
				}
			}
			if e := profile.ValidateShortcut(value); e != nil {
				if errors.Is(e, profile.ErrShortcutRefused) {
					return fail("RefusedConfigSetting", fmt.Sprintf("can't change %s with gx config; %s", key, e))
				}
				return invalidShortcut()
			}
		}
		file = configSettingsPath(root)
		changed, err = profile.SetShortcut(root, chord, value)
	} else if sandboxKey(key) {
		var selected *string
		if op == "set" {
			if !profile.ValidSandboxName(words[2]) {
				return fail("InvalidConfigValue", fmt.Sprintf("invalid value for %s: %s (use 1 to 100 letters, digits, -, _, or .; the names . and .. are not allowed)", key, escapeTranscript(words[2], false)))
			}
			selected = &words[2]
			value = *selected
		}
		file = configSettingsPath(root)
		changed, err = profile.SetSandboxName(root, key, selected)
	} else if key == "theme" {
		raw := ""
		if op == "set" {
			raw = words[2]
			if !profile.ValidThemeName(raw) {
				themes := strings.TrimSuffix(configSettingsPath(root), profile.SettingsFile) + "themes"
				return fail("InvalidConfigValue", fmt.Sprintf("invalid value for theme: %s (use off for the terminal's own colors, fx for gx's own (the default), light, dark, a theme gx ships (see /theme), or the name of a theme file in %s or an enabled mod)", gateway.SafeLine(raw), themes))
			}
		}
		var saved string
		saved, changed, err = profile.SetTheme(root, raw)
		if err != nil && !errors.Is(err, profile.ErrInvalidSettingsFormat) {
			return fail("InvalidConfigValue", gateway.SafeLine(err.Error()))
		}
		if op == "set" {
			value = saved
		}
		file = configSettingsPath(root)
	} else if key == profile.UpdateChannel {
		raw := ""
		if op == "set" {
			raw, err = profile.ParseUpdateChannel(words[2])
			if err != nil {
				return fail("InvalidConfigValue", err.Error())
			}
			value = raw
		}
		changed, err = profile.SetUpdateChannel(root, raw)
		file = configSettingsPath(root)
	} else if key == "effort" {
		raw := ""
		if op == "set" {
			raw = words[2]
			if _, e := model.ParseEffort(raw); e != nil {
				return fail("InvalidConfigValue", fmt.Sprintf("invalid value for effort: %s (use auto or an effort name such as high)", gateway.SafeLine(raw)))
			}
			value = raw
		}
		changed, err = profile.SetEffort(root, raw)
		file = configSettingsPath(root)
	} else if placementKey {
		tool := strings.TrimPrefix(key, "tool_placement.")
		if !profile.IsMovableTool(tool) {
			return fail("RefusedConfigSetting", "can't change "+key+" with gx config; set tool_placement.<tool> to toolbox or direct, for one of "+strings.Join(profile.MovableTools(), ", "))
		}
		raw := ""
		if op == "set" {
			var ok bool
			raw, ok = profile.PlacementValue(words[2])
			if !ok {
				return fail("InvalidConfigValue", fmt.Sprintf("invalid value for %s: %s (use toolbox or direct)", key, words[2]))
			}
			value = raw
		}
		changed, err = profile.SetToolPlacement(root, tool, raw)
		file = configSettingsPath(root)
	} else if profile.NumericSetting(key) {
		var limit *uint64
		if op == "set" {
			n, err := parseConfigLimit(key, words[2])
			if err != nil {
				return fail("InvalidConfigValue", err.Error())
			}
			limit = &n
			value = n
		}
		file = configSettingsPath(root)
		changed, err = profile.SaveLimit(root, key, limit)
	} else {
		var enabled *bool
		if op == "set" {
			v := false
			switch words[2] {
			case "on", "true":
				v = true
			case "off", "false":
			default:
				return fail("InvalidConfigValue", fmt.Sprintf("invalid value for %s: %s (use true or false)", key, words[2]))
			}
			enabled = &v
			value = v
		}
		if key == "context" || key == "fast_mode" {
			file = configSettingsPath(root)
			changed, err = profile.SaveAgentSwitch(root, key, enabled)
		} else if soundKey {
			file = configSettingsPath(root)
			changed, err = profile.SetSoundField(root, strings.TrimPrefix(key, "sound."), enabled)
		} else if key == historyKey {
			file = configSettingsPath(root)
			changed, err = profile.SetPromptHistory(root, enabled)
		} else if statusKey {
			file = configSettingsPath(root)
			changed, err = profile.SetStatusLine(root, strings.TrimPrefix(key, "status_line."), enabled)
		} else if key == "provider_strict" || experimentalKey || key == profile.CacheWarming || key == profile.AutoUpgrade || key == profile.RexResumeRule || key == profile.RexSessionRename || key == profile.SessionTitles || key == profile.MessageBackground || key == profile.SlashMenuCategories || key == profile.CollapseToolCalls || key == profile.UltrafastSetting {
			file = configSettingsPath(root)
			changed, err = profile.SetJSONBoolSetting(root, key, enabled)
		} else {
			changed, err = profile.SetBoolSetting(root, name, enabled)
		}
	}
	var code, reason string
	var shortcutProblem *profile.ShortcutProblem
	switch {
	case errors.Is(err, profile.ErrShortcutOccupied):
		code, reason = "ShortcutOccupied", err.Error()
	case errors.As(err, &shortcutProblem):
		code, reason = "ShortcutInvalid", "the shortcuts would not load; fix or unset the invalid entry first"
	case errors.Is(err, profile.ErrInvalidSettingsFormat):
		code, reason = "InvalidSettingsFormat", "it isn't valid JSON; fix it or move it aside"
	case errors.Is(err, profile.ErrSettingsPrimaryTooLarge):
		code, reason = "SettingsPrimaryTooLarge", "it is larger than 64 KiB; remove settings you no longer use"
	case errors.Is(err, profile.ErrUnsafeSettingsPath):
		code, reason = "DurablePathUnsafe", "gx keeps settings only in a regular file in a folder it owns, not through a symlink or a hard link"
	case errors.Is(err, profile.ErrSettingsTooLarge):
		code, reason = "SettingsTooLarge", "SettingsTooLarge"
	}
	if code != "" {
		msg := fmt.Sprintf("failed to save %s: %s", configSettingsPath(root), reason)
		if asJSON {
			if err := json.NewEncoder(out).Encode(map[string]string{"kind": "config", "error": msg, "code": code}); err != nil {
				return err
			}
			return errReported
		}
		return errors.New(msg)
	}
	if err != nil {
		return err
	}
	if asJSON {
		return json.NewEncoder(out).Encode(map[string]any{"kind": "config", "action": op, "key": key, "value": value, "changed": changed, "file": file})
	}
	if preset, ok := value.(map[string]any); shortcutKey && ok {
		encoded, err := json.Marshal(preset)
		if err != nil {
			return err
		}
		value = string(encoded)
	}
	if value == nil && !changed {
		_, err = fmt.Fprintf(out, "%s isn't set in %s.\n", key, file)
	} else if value != nil && !changed {
		_, err = fmt.Fprintf(out, "%s is already %v.\n", key, value)
	} else if value == nil {
		_, err = fmt.Fprintf(out, "%s removed from %s.\n", key, file)
	} else {
		_, err = fmt.Fprintf(out, "%s set to %v in %s.\n", key, value, file)
	}
	return err
}

// The CLI accepts 32-bit limits even on hosts that can read larger saved values.
func parseConfigLimit(key, raw string) (uint64, error) {
	n, ok := profile.ParseLimit(key, raw)
	if ok && n <= math.MaxUint32 {
		return n, nil
	}
	hint := "use a whole number of steps; 0 means no limit"
	switch key {
	case profile.ToolBytesSetting:
		hint = "use a whole number of bytes, at least 1024"
	case profile.CompactSetting:
		hint = "use a whole number from 10 to 80"
	}
	return 0, fmt.Errorf("invalid value for %s: %s (%s)", key, raw, hint)
}

// Config inspection exposes object members even when the setting expects a
// scalar. Effective reads replace only that setting's own value with its default.
func appendAgentConfigEntry(entries []configEntry, entry configEntry, raw json.RawMessage, includeValue bool) []configEntry {
	children := false
	for key, value := range jsonwire.ObjectFields(raw) {
		children = true
		child := entry
		child.Key += "." + key
		entries = appendAgentConfigEntry(entries, child, value, true)
	}
	if !children && includeValue {
		entry.Value = raw
		entries = append(entries, entry)
	}
	return entries
}

type configEntry struct {
	Key       string `json:"key"`
	Value     any    `json:"value"`
	Origin    string `json:"origin"`
	File      string `json:"file,omitempty"`
	Variable  string `json:"variable,omitempty"`
	Workspace string `json:"workspace,omitempty"`
}

func sandboxKey(key string) bool { return key == profile.SandboxTeam || key == profile.SandboxProject }

func settingFile(key string) string {
	switch key {
	case profile.StepSetting, profile.ToolBytesSetting, profile.CompactSetting:
		return key
	case "context":
		return profile.ContextSetting
	case "fast_mode":
		return profile.FastSetting
	case historyKey:
		return profile.HistorySetting
	}
	return ""
}
