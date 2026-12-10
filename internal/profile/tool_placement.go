package profile

import (
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"gx/schemas"
)

var movableTools = schemas.PropertyNames(false, "tool_placement")

func MovableTools() []string         { return slices.Clone(movableTools) }
func IsMovableTool(name string) bool { return slices.Contains(movableTools, name) }

func PlacementDiagnostic() string {
	return `config user: invalid_tool_placement; tool_placement keys must be built-in tools that can move (` + strings.Join(movableTools, ", ") + `) with the value "toolbox" or "direct"`
}

func DefaultPlacement(name string) string {
	if name == "install_skill" {
		return "toolbox"
	}
	return "direct"
}

func PlacementValue(raw string) (string, bool) {
	value := strings.ToLower(raw)
	return value, value == "direct" || value == "toolbox"
}

// ResolveToolPlacement applies complete, valid groups in ascending precedence.
func ResolveToolPlacement(root, dir string) (map[string]string, int, error) {
	layers, err := readSettingsLayers(root, dir)
	if err != nil {
		return nil, 0, err
	}
	values := map[string]string{}
	malformed := 0
	for _, layer := range layers {
		if layer.Placement == nil {
			continue
		}
		var group map[string]string
		if err := json.Unmarshal(layer.Placement, &group); err != nil || group == nil {
			malformed++
			continue
		}
		valid := true
		for name, raw := range group {
			value, ok := PlacementValue(raw)
			if !IsMovableTool(name) || !ok {
				valid = false
				break
			}
			group[name] = value
		}
		if !valid {
			malformed++
			continue
		}
		maps.Copy(values, group)
	}
	return values, malformed, nil
}

func SetToolPlacement(root, name, value string) (bool, error) {
	return editSettings(root, nil, value != "", func(doc map[string]any) (bool, error) {
		group, ok := doc["tool_placement"].(map[string]any)
		if value != "" {
			if !ok {
				if _, exists := doc["tool_placement"]; exists {
					return false, ErrInvalidSettingsFormat
				}
				group = map[string]any{}
				doc["tool_placement"] = group
			}
			changed := group[name] != value
			group[name] = value
			return changed, nil
		}
		remove := func(layer map[string]any) bool {
			group, _ := layer["tool_placement"].(map[string]any)
			if _, exists := group[name]; !exists {
				return false
			}
			delete(group, name)
			if len(group) == 0 {
				delete(layer, "tool_placement")
			}
			return true
		}
		changed := remove(doc)
		workspaces, _ := doc["workspaces"].(map[string]any)
		for path, raw := range workspaces {
			local, _ := raw.(map[string]any)
			if remove(local) {
				changed = true
				if len(local) == 0 {
					delete(workspaces, path)
				}
			}
		}
		return changed, nil
	})
}
