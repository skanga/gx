package profile

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"gx/internal/filelock"
	"gx/internal/jsonwire"
	"gx/internal/model"
	"gx/internal/safepath"
)

const HistorySetting = "prompt-history.enabled"
const FastSetting = "fast-mode.enabled"
const ContextSetting = "context.enabled"

func BoolSetting(root, name string) (enabled, configured bool, err error) {
	enabled, configured, _, err = readBoolSetting(root, name)
	return
}

// FastBinding identifies the provider connection and model without storing the URL.
func FastBinding(connection, id string) string {
	if id == "" {
		return ""
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(connection+"\x00"+id)))
}

func FastDefault(root string) (bool, string, error) {
	enabled, _, binding, err := readBoolSetting(root, FastSetting)
	return enabled, binding, err
}

func readBoolSetting(root, name string) (bool, bool, string, error) {
	path := filepath.Join(root, name)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return name != FastSetting, false, "", nil
	}
	if err != nil {
		return false, false, "", err
	}
	invalid := fmt.Errorf("invalid saved setting %s", name)
	if !info.Mode().IsRegular() || info.Size() > 96 {
		return false, false, "", invalid
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return false, false, "", err
	}
	raw, binding, bound := strings.Cut(strings.TrimSpace(string(data)), " ")
	if bound {
		if name != FastSetting || raw != "true" || len(binding) != sha256.Size*2 {
			return false, false, "", invalid
		}
		if _, err := hex.DecodeString(binding); err != nil {
			return false, false, "", invalid
		}
	}
	switch raw {
	case "true":
		return true, true, binding, nil
	case "false":
		return false, true, "", nil
	}
	return false, false, "", invalid
}

// PromptHistoryEnabled includes the legacy gx preference and the current
// workspace override. An unreadable preference disables history for the run.
func PromptHistoryEnabled(root, repo string) (bool, error) {
	values, _, err := ProfileFlags(root, repo)
	if err != nil {
		return false, err
	}
	return values["prompt_history.enabled"], nil
}

func SetPromptHistory(root string, value *bool) (bool, error) {
	changed, err := setProfileFlag(root, "prompt_history", "enabled", value, true)
	if err != nil {
		return false, err
	}
	if _, err := os.Lstat(filepath.Join(root, HistorySetting)); errors.Is(err, os.ErrNotExist) {
		return changed, nil
	}
	retired, err := SetBoolSetting(root, HistorySetting, nil)
	return changed || retired, err
}

func SetBoolSetting(root, name string, enabled *bool) (bool, error) {
	return setBoolSetting(root, name, enabled, "")
}

func SaveFast(root string, enabled bool, binding string) error {
	if !enabled {
		binding = ""
	}
	_, err := setBoolSetting(root, FastSetting, &enabled, binding)
	return err
}

func setBoolSetting(root, name string, enabled *bool, binding string) (bool, error) {
	if err := os.MkdirAll(root, 0700); err != nil {
		return false, err
	}
	lock, err := filelock.Try(filepath.Join(root, name+".lock"))
	if err != nil {
		return false, err
	}
	defer lock.Close()
	old, exists, oldBinding, err := readBoolSetting(root, name)
	if err != nil {
		return false, err
	}
	path := filepath.Join(root, name)
	if enabled == nil {
		if !exists {
			return false, nil
		}
		if err = os.Remove(path); err != nil {
			return false, err
		}
		return true, filelock.SyncDir(root)
	}
	if exists && old == *enabled && oldBinding == binding {
		return false, nil
	}
	raw := strconv.FormatBool(*enabled)
	if binding != "" {
		raw += " " + binding
	}
	err = replaceFile(path, []byte(raw+"\n"))
	return err == nil, err
}

// ProjectSettings reads the defaults in the launch directory.
func ProjectSettings(dir string) (map[string]json.RawMessage, string, error) {
	data, name, err := ProjectSettingsJSON(dir)
	if err != nil || data == nil {
		return nil, name, err
	}
	var obj map[string]json.RawMessage
	if json.Unmarshal(data, &obj) != nil {
		return nil, "", nil
	}
	return obj, name, nil
}

func ProjectSettingsJSON(dir string) (json.RawMessage, string, error) {
	data, name, err := projectSettingsDocument(dir)
	return settingsObject(data), name, err
}

func projectSettingsDocument(dir string) (json.RawMessage, string, error) {
	for _, name := range []string{".gx.json", ".fx.json"} {
		b, err := readSettingsDocument(filepath.Join(dir, name))
		if b == nil && err == nil {
			continue
		}
		if err != nil {
			return nil, name, err
		}
		return b, name, nil
	}
	return nil, "", nil
}

const SettingsFile = "settings.json"

const FirstCallToolChoice = "first_call_tool_choice"

func ParseFirstToolChoice(value string) string {
	switch strings.ToLower(strings.Trim(value, " \t\r\n")) {
	case "auto":
		return "auto"
	case "none":
		return "none"
	}
	return ""
}

const ReviewModelSetting = "review_model"

func ReviewModelID(raw string) string {
	id := strings.Trim(raw, " \t\r\n")
	if model.ValidModelID(id) {
		return id
	}
	return ""
}

func (layer SettingsLayer) Reviewer() string {
	var id string
	if json.Unmarshal(layer.ReviewModel, &id) != nil {
		return ""
	}
	return ReviewModelID(id)
}

type SettingsLayer struct {
	FirstToolChoice         json.RawMessage
	ReviewModel             json.RawMessage
	Routing                 GatewayRouting
	Ultrafast               *bool
	Sound                   map[string]bool
	EffortWarning           string
	Effort                  string
	EnabledMCP, DisabledMCP []string
	AllMCP                  bool
	Placement               map[string]string
	Origin                  string
	Limits                  map[string]json.RawMessage
	Authorities             []string
}

type settingsLayer struct {
	FirstToolChoice json.RawMessage `json:"first_call_tool_choice"`
	ReviewModel     json.RawMessage `json:"review_model"`
	RoutingSettings
	Sound         json.RawMessage `json:"sound"`
	Permission    json.RawMessage `json:"permission"`
	Ultrafast     *bool           `json:"ultrafast_mode"`
	PromptHistory json.RawMessage `json:"prompt_history"`
	StatusLine    json.RawMessage `json:"status_line"`
	Directories   json.RawMessage `json:"additional_directories"`
	Effort        json.RawMessage `json:"effort"`
	EnabledMCP    []string        `json:"enabledMcpjsonServers"`
	DisabledMCP   []string        `json:"disabledMcpjsonServers"`
	AllMCP        bool            `json:"enableAllProjectMcpServers"`
	Placement     json.RawMessage `json:"tool_placement"`
	Limits        json.RawMessage `json:"context_limits"`
	Authorities   json.RawMessage `json:"skill_symlink_authorities"`
}

func SettingsJSON(storage string) (json.RawMessage, error) {
	data, err := readSettingsDocument(filepath.Join(storage, SettingsFile))
	return settingsObject(data), err
}

func readSettingsLayers(storage, root string) ([]settingsLayer, error) {
	data, err := SettingsJSON(storage)
	if err != nil || data == nil {
		return nil, err
	}
	path := filepath.Join(storage, SettingsFile)
	var settings struct {
		settingsLayer
		Workspaces map[string]json.RawMessage `json:"workspaces"`
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var local settingsLayer
	if raw := settings.Workspaces[root]; raw != nil {
		if err := json.Unmarshal(raw, &local); err != nil {
			return nil, fmt.Errorf("%s: workspace settings: %w", path, err)
		}
	}
	return []settingsLayer{settings.settingsLayer, local}, nil
}

const UltrafastSetting = "ultrafast_mode"

func UltrafastDefault(root, repo string) (bool, error) {
	layers, err := readSettingsLayers(root, repo)
	if err != nil {
		return false, err
	}
	enabled := false
	for _, layer := range layers {
		if layer.Ultrafast != nil {
			enabled = *layer.Ultrafast
		}
	}
	return enabled, nil
}

// SetUltrafastDefault updates an existing workspace override or the global preference.
func SetUltrafastDefault(root, repo string, enabled bool) error {
	_, err := editSettings(root, nil, true, func(doc map[string]any) (bool, error) {
		settings := doc
		workspaces, _ := doc["workspaces"].(map[string]any)
		local, _ := workspaces[repo].(map[string]any)
		if _, ok := local[UltrafastSetting]; ok {
			settings = local
		}
		changed := settings[UltrafastSetting] != enabled
		settings[UltrafastSetting] = enabled
		return changed, nil
	})
	return err
}

func ValidAuthority(path string) bool {
	return filepath.IsAbs(path) && !strings.Contains("/"+filepath.ToSlash(path)+"/", "/../")
}

func SettingsLayers(storage, root string) ([]SettingsLayer, error) {
	settings, err := readSettingsLayers(storage, root)
	if err != nil {
		return nil, err
	}
	var layers []SettingsLayer
	for index, layer := range settings {
		origin := []string{"global", "workspace"}[index]
		entry := SettingsLayer{FirstToolChoice: layer.FirstToolChoice, ReviewModel: layer.ReviewModel, Routing: layer.RoutingSettings.Effective(), Ultrafast: layer.Ultrafast, Origin: origin, EnabledMCP: layer.EnabledMCP, DisabledMCP: layer.DisabledMCP, AllMCP: layer.AllMCP}
		entry.Sound, err = soundFields(layer.Sound)
		if err != nil {
			return nil, err
		}
		if len(layer.Effort) > 0 && string(layer.Effort) != "null" {
			var raw string
			err := json.Unmarshal(layer.Effort, &raw)
			if err == nil {
				entry.Effort, err = model.ParseEffort(raw)
			}
			if err != nil {
				entry.EffortWarning = fmt.Sprintf("ignoring invalid %s effort in %s", origin, SettingsFile)
			}
		}
		if layer.Placement != nil && (json.Unmarshal(layer.Placement, &entry.Placement) != nil || entry.Placement == nil) {
			return nil, fmt.Errorf("%s: %s tool_placement must be an object mapping tools to placements", SettingsFile, origin)
		}
		if layer.Limits != nil {
			if json.Unmarshal(layer.Limits, &entry.Limits) != nil || entry.Limits == nil {
				return nil, fmt.Errorf("%s: %s context_limits must be an object", SettingsFile, origin)
			}
		}
		if layer.Authorities != nil {
			if err := json.Unmarshal(layer.Authorities, &entry.Authorities); err != nil || entry.Authorities == nil || len(entry.Authorities) > 32 {
				return nil, errors.New("skill_symlink_authorities must be an array of at most 32 absolute directory paths")
			}
			for _, path := range entry.Authorities {
				if !ValidAuthority(path) {
					return nil, fmt.Errorf("invalid skill_symlink_authorities directory %q", path)
				}
			}
		}
		layers = append(layers, entry)
	}
	return layers, nil
}

const RexResumeRule = "rex_resume_rule"

const MessageBackground = "message_background"
const SlashMenuCategories = "slash_menu_categories"
const CollapseToolCalls = "collapse_tool_calls"
const SessionTitles = "session_titles"
const RexSessionRename = "rex_session_rename"

const SandboxExecution = "experimental.sandbox_execution"

const HooksSetting = "experimental.hooks"
const WorkspaceCaptureSetting = "experimental.workspace_capture"
const MonitorSetting = "experimental.monitor"

const maxSettingsBytes = 64 * 1024

var ErrUnsafeSettingsPath = errors.New("unsafe settings file")
var ErrSettingsPrimaryTooLarge = errors.New("settings file exceeds 64 KiB")
var ErrSettingsTooLarge = errors.New("updated settings exceed 64 KiB")

var ErrInvalidSettingsFormat = errors.New("invalid settings format")

type ExperimentalLayer struct {
	Origin, Workspace string
	Raw               json.RawMessage
	Flags             map[string]bool
}

// Only the user profile can enable these features. Preserve raw values for
// config inspection, including those from a malformed settings layer.
func ExperimentalLayers(storage, repo string) ([]ExperimentalLayer, error) {
	data, err := SettingsJSON(storage)
	if err != nil || data == nil {
		return nil, err
	}
	return decodeExperimentalLayers(data, repo)
}

func decodeExperimentalLayers(data []byte, repo string) ([]ExperimentalLayer, error) {
	type layer struct{ Experimental json.RawMessage }
	var doc struct {
		layer
		Workspaces map[string]json.RawMessage
	}
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, err
	}
	var local layer
	if raw := doc.Workspaces[repo]; raw != nil && repo != "" {
		if err := json.Unmarshal(raw, &local); err != nil {
			return nil, err
		}
	}
	var result []ExperimentalLayer
	for _, l := range []ExperimentalLayer{{Origin: "global", Raw: doc.Experimental}, {Origin: "workspace", Workspace: repo, Raw: local.Experimental}} {
		if l.Raw == nil {
			continue
		}
		l.Flags = experimentalFlags(l.Raw)
		result = append(result, l)
	}
	return result, nil
}

func experimentalFlags(raw json.RawMessage) map[string]bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return nil
	}
	flags := make(map[string]bool)
	for _, key := range []string{HooksSetting, MonitorSetting, SandboxExecution, WorkspaceCaptureSetting} {
		switch string(fields[strings.TrimPrefix(key, "experimental.")]) {
		case "":
			continue
		case "true":
			flags[key] = true
		case "false":
			flags[key] = false
		default:
			return nil
		}
	}
	return flags
}

func experimentalEnabled(layers []ExperimentalLayer, key string) bool {
	var enabled bool
	for _, l := range layers {
		if v, ok := l.Flags[key]; ok {
			enabled = v
		}
	}
	return enabled
}

func ExperimentalEnabled(storage, repo, key string) (bool, error) {
	layers, err := ExperimentalLayers(storage, repo)
	return experimentalEnabled(layers, key), err
}

func DefaultJSONBool(key string) bool {
	return key != CollapseToolCalls && key != MessageBackground && !strings.HasPrefix(key, "experimental.")
}

func JSONBoolSetting(storage, key string) (bool, bool, error) {
	data, err := SettingsJSON(storage)
	if err != nil || data == nil {
		return DefaultJSONBool(key), false, err
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(data, &doc); err != nil {
		return false, false, err
	}
	leaf := key
	if parent, child, nested := strings.Cut(key, "."); nested {
		if raw := doc[parent]; raw != nil {
			var fields map[string]json.RawMessage
			if err := json.Unmarshal(raw, &fields); err != nil {
				return false, false, err
			}
			doc = fields
		} else {
			doc = nil
		}
		leaf = child
	}
	switch string(doc[leaf]) {
	case "":
		return DefaultJSONBool(key), false, nil
	case "true":
		return true, true, nil
	case "false":
		return false, true, nil
	default:
		return false, false, fmt.Errorf("%s must be a boolean", key)
	}
}

// WorkspaceBoolPreference identifies global switches formerly saved per workspace.
func WorkspaceBoolPreference(key string) bool {
	return key == SessionTitles || key == SlashMenuCategories || key == CollapseToolCalls || key == MessageBackground || key == RexSessionRename
}

func WorkspacePreferenceEnabled(storage, repo, key string) (bool, error) {
	if !WorkspaceBoolPreference(key) {
		return false, fmt.Errorf("unknown workspace preference %q", key)
	}
	raw, err := SettingsJSON(storage)
	enabled := DefaultJSONBool(key)
	if err != nil || raw == nil {
		return enabled, err
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return false, err
	}
	var workspaces map[string]json.RawMessage
	if data := doc["workspaces"]; repo != "" && data != nil {
		if err := json.Unmarshal(data, &workspaces); err != nil {
			return false, err
		}
	}
	var workspace map[string]json.RawMessage
	if data := workspaces[repo]; data != nil {
		if err := json.Unmarshal(data, &workspace); err != nil {
			return false, err
		}
	}
	for _, v := range []json.RawMessage{doc[key], workspace[key]} {
		switch string(v) {
		case "":
		case "true":
			enabled = true
		case "false":
			enabled = false
		default:
			return false, fmt.Errorf("%s must be a boolean", key)
		}
	}
	return enabled, nil
}

func migrateWorkspaceBool(storage, key string, doc map[string]any) (bool, error) {
	workspaces, _ := doc["workspaces"].(map[string]any)
	changed := false
	for path, raw := range workspaces {
		w, _ := raw.(map[string]any)
		if _, ok := w[key]; !ok {
			continue
		}
		delete(w, key)
		if len(w) == 0 {
			delete(workspaces, path)
		}
		changed = true
	}
	if !changed || key == MessageBackground || key == RexSessionRename {
		return changed, nil
	}
	return true, backupMigratedPreference(storage, key)
}

func backupMigratedPreference(storage, key string) error {
	// editSettings still holds the profile writer lock. Keep the original
	// bytes recoverable before committing any removals.
	original, err := SettingsJSON(storage)
	if err != nil {
		return err
	}
	dir, err := settingsBackupDir(storage)
	if err != nil {
		return err
	}
	return replaceFile(filepath.Join(dir, "settings.json.preference-migration."+key+".json"), original)
}

func SetJSONBoolSetting(root, key string, value *bool) (bool, error) {
	if parent, child, nested := strings.Cut(key, "."); nested {
		return setNestedBool(root, parent, child, value)
	}
	return editSettings(root, nil, value != nil, func(node map[string]any) (bool, error) {
		migrated := false
		if WorkspaceBoolPreference(key) {
			var err error
			migrated, err = migrateWorkspaceBool(root, key, node)
			if err != nil {
				return false, err
			}
		}
		old, exists := node[key]
		if value == nil {
			delete(node, key)
			return exists || migrated, nil
		}
		node[key] = *value
		return old != *value || migrated, nil
	})
}

func setNestedBool(storage, parent, field string, value *bool) (bool, error) {
	return editSettings(storage, nil, value != nil, func(doc map[string]any) (bool, error) {
		raw, exists := doc[parent]
		group, ok := raw.(map[string]any)
		if exists && !ok {
			return false, fmt.Errorf("%s must be an object: %w", parent, ErrInvalidSettingsFormat)
		}
		if value == nil {
			if _, ok := group[field]; !ok {
				return false, nil
			}
			delete(group, field)
			if len(group) == 0 {
				delete(doc, parent)
			}
			return true, nil
		}
		if group == nil {
			group = map[string]any{}
			doc[parent] = group
		}
		changed := group[field] != *value
		group[field] = *value
		return changed, nil
	})
}

// SetEffort changes the profile preference. An empty value removes it.
func SetEffort(root, value string) (bool, error) {
	return editSettings(root, nil, value != "", func(node map[string]any) (bool, error) {
		old, exists := node["effort"]
		if value == "" {
			delete(node, "effort")
			return exists, nil
		}
		level, err := model.ParseEffort(value)
		if err != nil {
			return false, err
		}
		if text, ok := old.(string); ok {
			if previous, err := model.ParseEffort(text); err == nil && previous == level {
				return false, nil
			}
		}
		node["effort"] = level
		return true, nil
	})
}

// SetToolPlacement changes a single leaf while preserving other profile and
// workspace settings, including settings this version does not interpret.
func SetToolPlacement(root, repo, name, value string) (bool, error) {
	keys := []string{"tool_placement"}
	if repo != "" {
		keys = []string{"workspaces", repo, "tool_placement"}
	}
	return editSettings(root, keys, value != "", func(node map[string]any) (bool, error) {
		// Update the spelling already present in a profile imported from fx.
		for existing := range node {
			if existing != name && CanonicalToolName(existing) == name {
				if _, conflict := node[name]; conflict {
					return false, fmt.Errorf("duplicate tool_placement for %s", name)
				}
				name = existing
				break
			}
		}
		old, exists := node[name]
		if value == "" {
			if !exists {
				return false, nil
			}
			delete(node, name)
		} else {
			if old == value {
				return false, nil
			}
			node[name] = value
		}
		return true, nil
	})
}

func editSettings(root string, keys []string, create bool, edit func(map[string]any) (bool, error)) (bool, error) {
	if err := os.MkdirAll(root, 0700); err != nil {
		return false, err
	}
	path := filepath.Join(root, SettingsFile)
	// fx allows two seconds for another settings writer to finish. Read the
	// document under the acquired lock so both writers' changes survive.
	deadline := time.Now().Add(2 * time.Second)
	lock, err := filelock.Try(path + ".lock")
	for errors.Is(err, filelock.ErrBusy) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
		lock, err = filelock.Try(path + ".lock")
	}
	if err != nil {
		return false, err
	}
	defer lock.Close()
	var original []byte
	obj := map[string]any{}
	info, err := os.Lstat(path)
	if err == nil {
		if info.Size() > maxSettingsBytes && info.Mode().IsRegular() {
			return false, ErrSettingsPrimaryTooLarge
		}
		if !info.Mode().IsRegular() {
			return false, ErrUnsafeSettingsPath
		}
		// Read the same checked file for parsing and backup. Resolve the
		// profile directory separately so the settings entry cannot be a link.
		canonical, err := filepath.EvalSymlinks(root)
		if err != nil {
			return false, err
		}
		canonical, err = filepath.Abs(canonical)
		if err != nil {
			return false, err
		}
		primary := filepath.Join(canonical, SettingsFile)
		f, err := safepath.OpenSessionFile(primary)
		if errors.Is(err, os.ErrInvalid) {
			// Some Go ports cannot report hard-link counts.
			f, err = safepath.Open(primary, false)
		}
		if err != nil {
			if errors.Is(err, os.ErrPermission) {
				return false, err
			}
			return false, fmt.Errorf("%w: %v", ErrUnsafeSettingsPath, err)
		}
		data, err := io.ReadAll(io.LimitReader(f, maxSettingsBytes+1))
		f.Close()
		if err != nil {
			return false, err
		}
		if len(data) > maxSettingsBytes {
			return false, ErrSettingsPrimaryTooLarge
		}
		if !jsonwire.Valid(data) || !jsonwire.ValidWithinDepth(string(data), len(data)) {
			_ = copySettings(root, "corrupt", data, 3)
			return false, fmt.Errorf("invalid settings file %s: %w", path, ErrInvalidSettingsFormat)
		}
		original = data
		dec := json.NewDecoder(bytes.NewReader(data))
		dec.UseNumber()
		if err := dec.Decode(&obj); err != nil || obj == nil {
			_ = copySettings(root, "corrupt", data, 3)
			return false, fmt.Errorf("invalid settings file %s: %w", path, ErrInvalidSettingsFormat)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	node := obj
	for _, key := range keys {
		raw, exists := node[key]
		child, ok := raw.(map[string]any)
		if exists && !ok {
			return false, fmt.Errorf("expected object at %s in %s", key, path)
		}
		if !exists {
			if !create {
				return false, nil
			}
			child = map[string]any{}
			node[key] = child
		}
		node = child
	}
	changed, err := edit(node)
	if err != nil || !changed {
		return false, err
	}
	data, err := encodeSettings(original, obj)
	if err != nil {
		return false, err
	}
	if len(data)+1 > maxSettingsBytes {
		return false, ErrSettingsTooLarge
	}
	if original != nil {
		_ = copySettings(root, "backup", original, 5)
	} // Ordinary backups are best effort, as in fx.
	err = replaceFile(path, append(data, '\n'))
	return err == nil, err
}

// CanonicalToolName keeps placement settings and profile access rules shared with the original gx names.
func CanonicalToolName(name string) string {
	switch name {
	case "glob_files":
		return "list_files"
	case "grep_files":
		return "search"
	default:
		return name
	}
}

func DecideMCP(root, repo string, names []string, approve bool) error {
	_, err := editSettings(root, []string{"workspaces", repo}, true, func(node map[string]any) (bool, error) {
		for _, key := range []string{"enabledMcpjsonServers", "disabledMcpjsonServers"} {
			var values []string
			if raw, ok := node[key]; ok {
				list, ok := raw.([]any)
				if !ok {
					return false, fmt.Errorf("invalid %s", key)
				}
				for _, item := range list {
					name, ok := item.(string)
					if !ok {
						return false, fmt.Errorf("invalid %s", key)
					}
					if !slices.Contains(names, name) {
						values = append(values, name)
					}
				}
			}
			if approve == (key == "enabledMcpjsonServers") {
				values = append(values, names...)
			}
			if len(values) == 0 {
				delete(node, key)
			} else {
				node[key] = values
			}
		}
		return true, nil
	})
	return err
}

// TrustWorkspaceMCP keeps explicit per-server decisions when enabling folder trust.
func TrustWorkspaceMCP(root, repo string) error {
	_, err := editSettings(root, []string{"workspaces", repo}, true, func(node map[string]any) (bool, error) {
		if node["enableAllProjectMcpServers"] == true {
			return false, nil
		}
		node["enableAllProjectMcpServers"] = true
		return true, nil
	})
	return err
}

// RevokeWorkspaceMCP clears folder-wide approval and keeps per-server choices.
func RevokeWorkspaceMCP(root, repo string) (bool, error) {
	return editSettings(root, nil, false, func(doc map[string]any) (bool, error) {
		if _, ok := doc["workspaces"]; !ok {
			return false, nil
		}
		workspaces, ok := doc["workspaces"].(map[string]any)
		if !ok {
			return false, errors.New("workspaces must be an object")
		}
		if _, ok := workspaces[repo]; !ok {
			return false, nil
		}
		node, ok := workspaces[repo].(map[string]any)
		if !ok {
			return false, errors.New("workspace settings must be an object")
		}
		if node["enableAllProjectMcpServers"] != true {
			return false, nil
		}
		delete(node, "enableAllProjectMcpServers")
		if len(node) == 0 {
			delete(workspaces, repo)
		}
		if len(workspaces) == 0 {
			delete(doc, "workspaces")
		}
		return true, nil
	})
}
