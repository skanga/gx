package profile

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gx/internal/filelock"
	"gx/internal/jsonwire"
)

const StepSetting = "max_agent_steps"
const StepEnv = "GX_MAX_AGENT_STEPS"

const ToolBytesSetting = "max_tool_result_bytes"
const DefaultToolBytes = 65536

const CompactSetting = "auto_compact_percent"
const DefaultCompactPercent = 80

func LimitEnv(key string) string {
	switch key {
	case StepSetting:
		return StepEnv
	case CompactSetting:
		return "GX_AUTO_COMPACT_PERCENT"
	}
	return ""
}

func NumericSetting(key string) bool {
	return key == StepSetting || key == ToolBytesSetting || key == CompactSetting
}

func ParseLimit(key, raw string) (uint64, bool) {
	if strings.HasPrefix(raw, "_") || strings.HasSuffix(raw, "_") {
		return 0, false
	}
	n, err := strconv.ParseUint(strings.ReplaceAll(raw, "_", ""), 10, 63)
	if err != nil {
		return 0, false
	}
	switch key {
	case StepSetting:
		return n, true
	case ToolBytesSetting:
		return n, n >= 1024
	case CompactSetting:
		return n, n >= 10 && n <= 80
	default:
		return 0, false
	}
}

func legacyLimit(root, key string) (uint64, bool, error) {
	path := filepath.Join(root, key)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if info.Mode().IsRegular() && info.Size() <= 32 {
		data, err := os.ReadFile(path)
		if err != nil {
			return 0, false, err
		}
		if n, ok := ParseLimit(key, strings.TrimSpace(string(data))); ok {
			return n, true, nil
		}
	}
	return 0, false, fmt.Errorf("invalid saved setting %s", key)
}

var agentSettingKeys = [...]string{"context", "fast_mode", StepSetting, ToolBytesSetting, CompactSetting}

func legacyAgentSetting(root, key string) (json.RawMessage, string, error) {
	if key == "context" || key == "fast_mode" {
		file := ContextSetting
		if key == "fast_mode" {
			file = FastSetting
		}
		v, set, err := BoolSetting(root, file)
		if !set || err != nil {
			return nil, file, err
		}
		return json.RawMessage(strconv.FormatBool(v)), file, nil
	}
	n, set, err := legacyLimit(root, key)
	if !set || err != nil {
		return nil, key, err
	}
	return json.RawMessage(strconv.FormatUint(n, 10)), key, nil
}

func validAgentSetting(key, raw string) bool {
	if key == "context" || key == "fast_mode" {
		return raw == "true" || raw == "false"
	}
	_, ok := ParseLimit(key, raw)
	return ok
}

// ValidProjectAgentSettings checks the settings a repository may supply for a turn.
func ValidProjectAgentSettings(fields map[string]json.RawMessage) bool {
	for _, key := range []string{"context", StepSetting, ToolBytesSetting} {
		if raw := fields[key]; raw != nil && !validAgentSetting(key, string(raw)) {
			return false
		}
	}
	return true
}

type AgentSettingEntry struct {
	Key, Origin, File, Workspace string
	Raw                          json.RawMessage
	Valid                        bool
}

// AgentSettingEntries returns global then workspace values. Inspection retains invalid
// values. Valid identifies entries from layers that can configure a turn.
func AgentSettingEntries(root, repo, key string, effective bool) ([]AgentSettingEntry, error) {
	read := StoredSettingsJSON
	if effective {
		read = SettingsJSON
	}
	raw, err := read(root)
	if err != nil {
		return nil, err
	}
	return agentSettingEntries(root, repo, key, raw)
}

func agentSettingEntries(root, repo, key string, raw json.RawMessage) ([]AgentSettingEntry, error) {
	var doc struct{ Workspaces map[string]json.RawMessage }
	if len(raw) != 0 {
		if err := json.Unmarshal(raw, &doc); err != nil {
			return nil, err
		}
	}
	repo = WorkspaceKey(doc.Workspaces, repo)
	var entries []AgentSettingEntry
	for _, layer := range []struct {
		origin, workspace string
		raw               json.RawMessage
	}{
		{"global", "", raw}, {"workspace", repo, doc.Workspaces[repo]},
	} {
		start := len(entries)
		seen := map[string]bool{}
		valid := true
		for k, v := range jsonwire.ObjectFields(layer.raw) {
			if k != "context" && k != "fast_mode" && !NumericSetting(k) {
				continue
			}
			seen[k] = true
			if !validAgentSetting(k, string(v)) {
				valid = false
			}
			if key == "" || key == k {
				entries = append(entries, AgentSettingEntry{Key: k, Raw: v, File: SettingsFile, Origin: layer.origin, Workspace: layer.workspace, Valid: true})
			}
		}
		if !valid {
			for i := start; i < len(entries); i++ {
				entries[i].Valid = false
			}
		}
		if layer.origin == "global" {
			for _, k := range agentSettingKeys {
				if seen[k] || key != "" && key != k {
					continue
				}
				raw, file, err := legacyAgentSetting(root, k)
				if err != nil {
					return nil, err
				}
				if raw != nil {
					entries = append(entries, AgentSettingEntry{Key: k, Raw: raw, File: file, Origin: "global", Valid: true})
				}
			}
		}
	}
	return entries, nil
}

func SaveLimit(root, key string, value *uint64) (bool, error) {
	if value == nil {
		return saveAgentSetting(root, key, nil)
	}
	return saveAgentSetting(root, key, json.Number(strconv.FormatUint(*value, 10)))
}

func SaveAgentSwitch(root, key string, value *bool) (bool, error) {
	if value == nil {
		return saveAgentSetting(root, key, nil)
	}
	return saveAgentSetting(root, key, *value)
}

func saveAgentSetting(root, key string, value any) (bool, error) {
	legacy, file, err := legacyAgentSetting(root, key)
	if err != nil {
		return false, err
	}
	path := filepath.Join(root, file)
	if legacy != nil {
		lock, err := filelock.Try(path + ".lock")
		if err != nil {
			return false, err
		}
		defer lock.Close()
		legacy, _, err = legacyAgentSetting(root, key)
		if err != nil {
			return false, err
		}
	}
	removeLegacy := func() error {
		if err := os.Remove(path); err != nil {
			return err
		}
		legacy = nil
		return filelock.SyncDir(root)
	}
	changed, err := editSettings(root, nil, value != nil, func(doc map[string]any) (bool, error) {
		old, exists := doc[key]
		migrated := false
		if key == "fast_mode" {
			migrated = clearFastBindings(doc, value != nil)
		}
		migrated = removeWorkspaceOverrides(key, doc) || migrated
		changed := exists || migrated
		if value == nil {
			delete(doc, key)
		} else {
			doc[key] = value
			changed = old != value || migrated
		}
		for _, k := range agentSettingKeys {
			if v, exists := doc[k]; exists {
				encoded, err := json.Marshal(v)
				if err != nil || !validAgentSetting(k, string(encoded)) {
					return false, ErrInvalidSettingsFormat
				}
			}
		}
		// Removing a shadowed legacy file first keeps its old value from
		// reappearing if the process exits just after committing the JSON.
		if value == nil && exists && legacy != nil {
			if err := removeLegacy(); err != nil {
				return false, err
			}
		}
		return changed, nil
	})
	if err != nil {
		return false, err
	}
	if legacy != nil {
		return true, removeLegacy()
	}
	return changed, nil
}
