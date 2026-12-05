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
	return editSettings(root, nil, value != nil, func(doc map[string]any) (bool, error) {
		fields, ok := doc["status_line"].(map[string]any)
		changed := false
		if value != nil {
			if !ok {
				fields = map[string]any{}
				doc["status_line"] = fields
			}
			changed = fields[key] != *value
			fields[key] = *value
		} else if _, exists := fields[key]; exists {
			changed = true
			delete(fields, key)
			if len(fields) == 0 {
				delete(doc, "status_line")
			}
		}
		// Old profiles could override context and session per workspace. An
		// explicit global edit retires that one override everywhere.
		if key != "workspace" {
			workspaces, _ := doc["workspaces"].(map[string]any)
			for _, raw := range workspaces {
				local, _ := raw.(map[string]any)
				flags, _ := local["status_line"].(map[string]any)
				if _, ok := flags[key]; ok {
					delete(flags, key)
					if len(flags) == 0 {
						delete(local, "status_line")
					}
					changed = true
				}
			}
		}
		return changed, nil
	})
}
