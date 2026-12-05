package profile

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gx/internal/filelock"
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

func SavedLimit(root, key string) (uint64, bool, error) {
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

func SaveLimit(root, key string, value *uint64) (bool, error) {
	if err := os.MkdirAll(root, 0700); err != nil {
		return false, err
	}
	path := filepath.Join(root, key)
	lock, err := filelock.Try(path + ".lock")
	if err != nil {
		return false, err
	}
	defer lock.Close()
	n, set, err := SavedLimit(root, key)
	if err != nil {
		return false, err
	}
	if value == nil {
		if !set {
			return false, nil
		}
		if err = os.Remove(path); err != nil {
			return false, err
		}
		return true, filelock.SyncDir(root)
	}
	if set && *value == n {
		return false, nil
	}
	err = replaceFile(path, []byte(strconv.FormatUint(*value, 10)+"\n"))
	return err == nil, err
}
