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

var numericKeys = [...]string{StepSetting, ToolBytesSetting, CompactSetting}

type LimitEntry struct {
	Key, Origin, File, Workspace string
	Raw                          json.RawMessage
}

// LimitEntries returns global then workspace values. Inspection retains invalid
// values, while runtime callers skip a layer with invalid numeric settings.
func LimitEntries(root, repo, key string, effective bool) ([]LimitEntry, error) {
	read := StoredSettingsJSON
	if effective {
		read = SettingsJSON
	}
	raw, err := read(root)
	if err != nil {
		return nil, err
	}
	var doc struct{ Workspaces map[string]json.RawMessage }
	if len(raw) != 0 {
		if err := json.Unmarshal(raw, &doc); err != nil {
			return nil, err
		}
	}
	repo = WorkspaceKey(doc.Workspaces, repo)
	var entries []LimitEntry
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
			if !NumericSetting(k) {
				continue
			}
			seen[k] = true
			if _, ok := ParseLimit(k, string(v)); !ok {
				valid = false
			}
			if key == "" || key == k {
				entries = append(entries, LimitEntry{Key: k, Raw: v, File: SettingsFile, Origin: layer.origin, Workspace: layer.workspace})
			}
		}
		if effective && !valid {
			entries = entries[:start]
		}
		if layer.origin == "global" {
			for _, k := range numericKeys {
				if seen[k] || key != "" && key != k {
					continue
				}
				n, set, err := legacyLimit(root, k)
				if err != nil {
					return nil, err
				}
				if set {
					entries = append(entries, LimitEntry{Key: k, Raw: json.RawMessage(strconv.FormatUint(n, 10)), File: k, Origin: "global"})
				}
			}
		}
	}
	return entries, nil
}

func SaveLimit(root, key string, value *uint64) (bool, error) {
	path := filepath.Join(root, key)
	_, legacy, err := legacyLimit(root, key)
	if err != nil {
		return false, err
	}
	if legacy {
		// Coordinate the migration with versions that still write the sidecar.
		lock, err := filelock.Try(path + ".lock")
		if err != nil {
			return false, err
		}
		defer lock.Close()
		_, legacy, err = legacyLimit(root, key)
		if err != nil {
			return false, err
		}
	}
	removeLegacy := func() error {
		if err := os.Remove(path); err != nil {
			return err
		}
		legacy = false
		return filelock.SyncDir(root)
	}
	changed, err := editSettings(root, nil, value != nil, func(doc map[string]any) (bool, error) {
		old, exists := doc[key]
		migrated := removeWorkspaceOverrides(key, doc)
		changed := exists || migrated
		if value == nil {
			delete(doc, key)
		} else {
			number := json.Number(strconv.FormatUint(*value, 10))
			doc[key] = number
			changed = old != number || migrated
		}
		for _, k := range numericKeys {
			if v, exists := doc[k]; exists {
				number, _ := v.(json.Number)
				if _, ok := ParseLimit(k, number.String()); !ok {
					return false, ErrInvalidSettingsFormat
				}
			}
		}
		// Removing a shadowed legacy file first keeps its old value from
		// reappearing if the process exits just after committing the JSON.
		if value == nil && exists && legacy {
			if err := removeLegacy(); err != nil {
				return false, err
			}
		}
		return changed, nil
	})
	if err != nil {
		return false, err
	}
	if legacy {
		return true, removeLegacy()
	}
	return changed, nil
}
