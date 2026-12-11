package profile

import (
	"encoding/json"
	"maps"
)

// LaunchPreference retains the profile workspace that supplied an effective
// value. An empty Workspace identifies the global profile.
type LaunchPreference struct {
	Value     any
	Workspace string
}

type LaunchPreferences map[string]LaunchPreference

func (prefs LaunchPreferences) Enabled(key string) bool {
	if value, ok := prefs[key].Value.(bool); ok {
		return value
	}
	return DefaultJSONBool(key)
}

// ReadLaunchPreferences merges profile layers separately. A malformed
// selection in a layer must not partially replace the inherited destination.
func ReadLaunchPreferences(storage, repo string) (LaunchPreferences, error) {
	raw, err := SettingsJSON(storage)
	if err != nil || raw == nil {
		return nil, err
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	var workspaces map[string]json.RawMessage
	if repo != "" && doc["workspaces"] != nil {
		if err := json.Unmarshal(doc["workspaces"], &workspaces); err != nil {
			return nil, err
		}
	}
	repo = WorkspaceKey(workspaces, repo)
	prefs := LaunchPreferences{}
	merge := func(fields map[string]json.RawMessage, workspace string) {
		for _, key := range []string{
			"context", "fast_mode", "fast_mode_model_bound", "yolo_acknowledged", "provider_strict", "ultrafast_mode",
			CacheWarming, SessionTitles, SlashMenuCategories, CollapseToolCalls, MessageBackground, RexSessionRename,
		} {
			if field := string(fields[key]); field != "" && field != "true" && field != "false" {
				return
			}
		}
		if theme := fields["theme"]; len(theme) > 0 && theme[0] != '"' {
			return
		}
		if raw := fields[UpdateChannel]; raw != nil {
			var name string
			if json.Unmarshal(raw, &name) != nil {
				return
			}
			if _, err := ParseUpdateChannel(name); err != nil {
				return
			}
		}
		values := LaunchPreferences{}
		for _, key := range []string{SandboxTeam, SandboxProject, AutoUpgrade, RexResumeRule} {
			field := fields[key]
			if field == nil {
				continue
			}
			var v any
			switch key {
			case SandboxTeam, SandboxProject:
				var name string
				if json.Unmarshal(field, &name) != nil || !ValidSandboxName(name) {
					return
				}
				v = name
			default:
				switch string(field) {
				case "true", "false":
					v = string(field) == "true"
				default:
					return
				}
			}
			values[key] = LaunchPreference{Value: v, Workspace: workspace}
		}
		maps.Copy(prefs, values)
	}
	merge(doc, "")
	var local map[string]json.RawMessage
	if repo != "" && json.Unmarshal(workspaces[repo], &local) == nil {
		merge(local, repo)
	}
	return prefs, nil
}
