package profile

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestWorkspaceLaunchPreferences(t *testing.T) {
	storage, repo := t.TempDir(), t.TempDir()
	for _, tc := range []struct {
		name                   string
		local                  map[string]any
		team, project          string
		autoUpgrade, rexResume bool
	}{
		{"inherit project", map[string]any{SandboxTeam: "local", AutoUpgrade: false, RexResumeRule: true}, "local", "app", false, true},
		{"invalid destination", map[string]any{SandboxTeam: "local", SandboxProject: "..", AutoUpgrade: false}, "global", "app", true, false},
		{"invalid switch", map[string]any{SandboxTeam: "local", RexResumeRule: nil}, "global", "app", true, false},
		{"mistyped sibling", map[string]any{SandboxTeam: "local", AutoUpgrade: false, "fast_mode": "true"}, "global", "app", true, false},
		{"false sibling", map[string]any{SandboxTeam: "local", AutoUpgrade: false, "fast_mode": false}, "local", "app", false, false},
		{"invalid compaction limit", map[string]any{SandboxTeam: "local", AutoUpgrade: false, CompactSetting: 81}, "global", "app", true, false},
		{"minimum tool result limit", map[string]any{SandboxTeam: "local", AutoUpgrade: false, ToolBytesSetting: 1024}, "local", "app", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := json.Marshal(map[string]any{SandboxTeam: "global", SandboxProject: "app", AutoUpgrade: true, RexResumeRule: false, "workspaces": map[string]any{repo: tc.local}})
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(storage, SettingsFile), data, 0600); err != nil {
				t.Fatal(err)
			}
			team, project, err := SandboxDestination(storage, repo)
			if err != nil || team != tc.team || project != tc.project {
				t.Fatalf("destination %q/%q, %v", team, project, err)
			}
			prefs, err := ReadLaunchPreferences(storage, repo)
			if err != nil || prefs.Enabled(AutoUpgrade) != tc.autoUpgrade || prefs.Enabled(RexResumeRule) != tc.rexResume {
				t.Fatalf("preferences %v, %v", prefs, err)
			}
		})
	}
}

func TestAgentLimitsInheritWhenWorkspaceSwitchIsMalformed(t *testing.T) {
	storage, repo := t.TempDir(), t.TempDir()
	data, err := json.Marshal(map[string]any{
		StepSetting:  27,
		"workspaces": map[string]any{repo: map[string]any{StepSetting: 9, CacheWarming: "true"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(storage, SettingsFile), data, 0600); err != nil {
		t.Fatal(err)
	}
	entries, err := AgentSettingEntries(storage, repo, StepSetting, true)
	if err != nil || len(entries) != 2 || !entries[0].Valid || entries[1].Valid {
		t.Fatalf("effective limit entries %v, %v", entries, err)
	}
}
