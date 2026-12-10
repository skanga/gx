package profile

import (
	"encoding/json"
	"strings"

	"gx/internal/jsonwire"
)

// An unset removes a binding only from layers that contained a fast preference.
// A new model or unbound speed choice retires all old bindings.
func clearFastBindings(doc map[string]any, all bool) bool {
	clear := func(layer map[string]any) bool {
		_, bound := layer["fast_mode_model_bound"]
		_, speed := layer["fast_mode"]
		if bound && (all || speed) {
			delete(layer, "fast_mode_model_bound")
			return true
		}
		return false
	}
	changed := clear(doc)
	workspaces, _ := doc["workspaces"].(map[string]any)
	for path, raw := range workspaces {
		layer, _ := raw.(map[string]any)
		if clear(layer) {
			changed = true
			if len(layer) == 0 {
				delete(workspaces, path)
			}
		}
	}
	return changed
}

// FastDefault returns the effective speed and, when all three preferences came
// from the same layer, the model to which the terminal's fast indicator belongs.
func FastDefault(root, repo, connection string) (bool, string, error) {
	data, err := SettingsJSON(root)
	if err != nil {
		return false, "", err
	}
	entries, err := agentSettingEntries(root, repo, "fast_mode", data)
	if err != nil {
		return false, "", err
	}
	var selected AgentSettingEntry
	for _, e := range entries {
		if e.Valid {
			selected = e
		}
	}
	if string(selected.Raw) != "true" {
		return false, "", nil
	}
	if selected.File == FastSetting {
		on, _, binding, err := readBoolSetting(root, FastSetting)
		return on, binding, err
	}
	if connection == "" {
		return true, "", nil
	}
	protocol, _, _ := strings.Cut(connection, ":")
	var doc struct{ Workspaces map[string]json.RawMessage }
	if err := json.Unmarshal(data, &doc); err != nil {
		return false, "", err
	}
	var savedModel, modelOrigin, bindingOrigin string
	var bound bool
	for _, layer := range []struct {
		origin string
		data   json.RawMessage
	}{
		{"global", data}, {"workspace", doc.Workspaces[WorkspaceKey(doc.Workspaces, repo)]},
	} {
		var modelID, legacyID string
		for key, val := range jsonwire.ObjectFields(layer.data) {
			switch key {
			case "fast_mode_model_bound":
				bound, bindingOrigin = string(val) == "true", layer.origin
			case "models":
				for name, raw := range jsonwire.ObjectFields(val) {
					if canonicalProvider(name) == protocol {
						_ = json.Unmarshal(raw, &modelID)
					}
				}
			case legacyModelKey(protocol):
				_ = json.Unmarshal(val, &legacyID)
			}
		}
		if modelID == "" {
			modelID = legacyID
		}
		if modelID != "" {
			savedModel, modelOrigin = modelID, layer.origin
		}
	}
	if bound && modelOrigin == selected.Origin && bindingOrigin == selected.Origin {
		return true, FastBinding(connection, savedModel), nil
	}
	return true, "", nil
}
