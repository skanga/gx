package profile

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
	"gx/internal/safepath"
)

func TestWorkspaceSettingsKeepSavedDOSName(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "Workspace with a long directory name")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	long, err := safepath.LongPath(dir)
	if err != nil {
		t.Fatal(err)
	}
	path, err := windows.UTF16PtrFromString(long)
	if err != nil {
		t.Fatal(err)
	}
	buf := make([]uint16, windows.MAX_LONG_PATH)
	n, err := windows.GetShortPathName(path, &buf[0], uint32(len(buf)))
	if err != nil {
		t.Fatal(err)
	}
	short := windows.UTF16ToString(buf[:n])
	if !strings.Contains(short, "~") {
		t.Skip("volume does not use DOS short names")
	}
	storage := t.TempDir()
	layers := map[string]map[string]bool{short: {SessionTitles: false}}
	raw, err := json.Marshal(map[string]any{"workspaces": layers})
	if err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(storage, SettingsFile)
	if err := os.WriteFile(settings, raw, 0600); err != nil {
		t.Fatal(err)
	}
	enabled, err := WorkspacePreferenceEnabled(storage, long, SessionTitles)
	if err != nil || enabled {
		t.Fatalf("workspace title preference: %v, %v", enabled, err)
	}
	if err := TrustWorkspaceMCP(storage, long); err != nil {
		t.Fatal(err)
	}
	raw, err = os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	var saved struct{ Workspaces map[string]map[string]bool }
	if err := json.Unmarshal(raw, &saved); err != nil || len(saved.Workspaces) != 1 || !saved.Workspaces[short]["enableAllProjectMcpServers"] {
		t.Fatalf("settings after edit: %s, %v", raw, err)
	}
}
