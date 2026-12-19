package profile

import (
	"encoding/json"
	"fmt"
	"maps"
)

func statusLineFields(raw json.RawMessage, global bool) (map[string]bool, error) {
	flags := map[string]bool{}
	var obj map[string]json.RawMessage
	if json.Unmarshal(raw, &obj) != nil {
		return flags, nil
	}
	for _, key := range []string{"context", "session", "workspace"} {
		if !global && key == "workspace" {
			continue
		}
		switch string(obj[key]) {
		case "":
		case "true":
			flags[key] = true
		case "false":
			flags[key] = false
		default:
			return flags, fmt.Errorf("status_line.%s must be a boolean", key)
		}
	}
	return flags, nil
}

// ProfileFlags resolves settings shared by the composer and config lookups.
// fx discards a layer when a known preference has an invalid value.
func ProfileFlags(root, repo string) (map[string]bool, []string, error) {
	history, _, err := BoolSetting(root, HistorySetting)
	if err != nil {
		return nil, nil, err
	}
	values := map[string]bool{"prompt_history.enabled": history}
	layers, err := readSettingsLayers(root, repo)
	if err != nil {
		return nil, nil, err
	}
	var malformed []string
	for i, layer := range layers {
		var prompt struct {
			Enabled json.RawMessage `json:"enabled"`
		}
		status, statusErr := statusLineFields(layer.StatusLine, i == 0)
		badPrompt := layer.PromptHistory != nil && (layer.PromptHistory[0] != '{' || json.Unmarshal(layer.PromptHistory, &prompt) != nil)
		raw := string(prompt.Enabled)
		if badPrompt || (raw != "" && raw != "true" && raw != "false") || statusErr != nil || (layer.StatusLine != nil && layer.StatusLine[0] != '{') {
			malformed = append(malformed, "user")
			continue
		}
		if raw != "" {
			values["prompt_history.enabled"] = raw == "true"
		}
		for k, v := range status {
			values["status_line."+k] = v
		}
	}
	return values, malformed, nil
}

func StatusLine(root, repo string) (map[string]bool, error) {
	values := map[string]bool{}
	layers, err := readSettingsLayers(root, repo)
	if err != nil {
		return values, err
	}
	for i, layer := range layers {
		flags, err := statusLineFields(layer.StatusLine, i == 0)
		if err != nil {
			return values, err
		}
		maps.Copy(values, flags)
	}
	return values, nil
}

func SetStatusLine(root, key string, value *bool) (bool, error) {
	switch key {
	case "context", "session", "workspace":
	default:
		return false, fmt.Errorf("unknown status line item %q", key)
	}
	return setProfileFlag(root, "status_line", key, value, key != "workspace")
}

// A global edit retires the same preference in older workspace overrides.
func setProfileFlag(root, group, key string, value *bool, retireWorkspace bool) (bool, error) {
	return editSettings(root, nil, value != nil, func(doc map[string]any) (bool, error) {
		fields, ok := doc[group].(map[string]any)
		changed := false
		if value != nil {
			if !ok {
				fields = map[string]any{}
				doc[group] = fields
			}
			changed = fields[key] != *value
			fields[key] = *value
		} else if _, exists := fields[key]; exists {
			changed = true
			delete(fields, key)
			if len(fields) == 0 {
				delete(doc, group)
			}
		}

		if retireWorkspace {
			workspaces, _ := doc["workspaces"].(map[string]any)
			migrated := false
			for path, raw := range workspaces {
				local, _ := raw.(map[string]any)
				flags, _ := local[group].(map[string]any)
				if _, ok := flags[key]; ok {
					delete(flags, key)
					if len(flags) == 0 {
						delete(local, group)
					}
					if len(local) == 0 {
						delete(workspaces, path)
					}
					migrated = true
				}
			}
			if migrated && value == nil {
				return true, nil
			}
			if migrated {
				prefix := group
				if group == "status_line" {
					prefix = "statusline"
				}
				return true, backupMigratedPreference(root, prefix+"_"+key)
			}
		}
		return changed, nil
	})
}
