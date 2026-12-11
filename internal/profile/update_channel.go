package profile

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

const AutoUpgrade = "auto_upgrade"

func AutoUpgradeDisabledByEnv() bool {
	v := os.Getenv("GX_AUTO_UPGRADE")
	return v == "0" || strings.EqualFold(v, "false")
}

const UpdateChannel = "update_channel"

func ParseUpdateChannel(value string) (string, error) {
	switch strings.ToLower(value) {
	case "stable":
		return "stable", nil
	case "dev":
		return "dev", nil
	default:
		return "", fmt.Errorf("invalid value for update_channel: %s (use stable or dev)", value)
	}
}

// SavedUpdateChannel reads only the profile-wide choice.
func SavedUpdateChannel(storage string) (string, error) {
	raw, err := SettingsJSON(storage)
	if raw == nil || err != nil {
		return "", err
	}
	var doc struct {
		Channel json.RawMessage `json:"update_channel"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", err
	}
	if doc.Channel == nil {
		return "", nil
	}
	var value string
	if err := json.Unmarshal(doc.Channel, &value); err != nil {
		return "", fmt.Errorf("update_channel must be stable or dev")
	}
	return ParseUpdateChannel(value)
}

// SetUpdateChannel removes the preference when value is empty.
func SetUpdateChannel(root, value string) (bool, error) {
	if value != "" {
		parsed, err := ParseUpdateChannel(value)
		if err != nil {
			return false, err
		}
		value = parsed
	}
	return editSettings(root, nil, value != "", func(doc map[string]any) (bool, error) {
		cleared := removeWorkspaceOverrides(UpdateChannel, doc)
		if cleared && value != "" {
			if err := backupMigratedPreference(root, UpdateChannel); err != nil {
				return false, err
			}
		}
		old, exists := doc[UpdateChannel]
		if value == "" {
			delete(doc, UpdateChannel)
			return exists || cleared, nil
		}
		if previous, ok := old.(string); ok && previous == value {
			return cleared, nil
		}
		doc[UpdateChannel] = value
		return true, nil
	})
}
