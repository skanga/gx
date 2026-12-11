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
