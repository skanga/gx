package profile

import "encoding/json"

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

// Agent limits and launch preferences inherit together when a profile layer
// contains an invalid value for one of these settings.
func validProfilePreference(key string, raw json.RawMessage) bool {
	switch key {
	case "context", "fast_mode", StepSetting, ToolBytesSetting, CompactSetting:
		return validAgentSetting(key, string(raw))
	case "fast_mode_model_bound", "yolo_acknowledged", "provider_strict", "ultrafast_mode", AutoUpgrade, RexResumeRule,
		CacheWarming, SessionTitles, SlashMenuCategories, CollapseToolCalls, MessageBackground, RexSessionRename:
		return string(raw) == "true" || string(raw) == "false"
	case "theme":
		return len(raw) > 0 && raw[0] == '"'
	case UpdateChannel, SandboxTeam, SandboxProject:
		var name string
		if json.Unmarshal(raw, &name) != nil {
			return false
		}
		if key == UpdateChannel {
			_, err := ParseUpdateChannel(name)
			return err == nil
		}
		return ValidSandboxName(name)
	default:
		return true
	}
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
		for key, raw := range fields {
			if !validProfilePreference(key, raw) {
				return
			}
		}
		for _, key := range []string{SandboxTeam, SandboxProject, AutoUpgrade, RexResumeRule} {
			if raw := fields[key]; raw != nil {
				var value any
				if json.Unmarshal(raw, &value) == nil {
					prefs[key] = LaunchPreference{Value: value, Workspace: workspace}
				}
			}
		}
	}
	merge(doc, "")
	var local map[string]json.RawMessage
	if repo != "" && json.Unmarshal(workspaces[repo], &local) == nil {
		merge(local, repo)
	}
	return prefs, nil
}
