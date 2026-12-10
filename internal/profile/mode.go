// Package profile stores user-selected gx preferences.
package profile

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

const ModeFile = "permission-mode"

type ModeChoice struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Description     string `json:"description"`
	PermissionLabel string `json:"-"`
}

func ModeChoices() []ModeChoice {
	return []ModeChoice{
		{"auto", "Auto", "Check actions with an automatic safety review instead of asking", "auto"},
		{"ask", "Ask", "Request permission before making any changes", "ask"},
		{"full-access", "Full access", "Run every action without gx permission checks", "yolo"},
	}
}

func ValidMode(mode string) bool {
	return mode == "ask" || mode == "auto" || mode == "full-access"
}

func PermissionMode(root string) (string, error) {
	return WorkspacePermissionMode(root, "")
}

type ModeSetting struct {
	Raw                     json.RawMessage
	Origin, File, Workspace string
}

func CanonicalPermissionMode(value string) string {
	switch strings.ToLower(value) {
	case "full access", "full-access", "yolo":
		return "full-access"
	case "auto":
		return "auto"
	case "ask":
		return "ask"
	}
	return ""
}

func (s ModeSetting) Mode() string {
	var value string
	if json.Unmarshal(s.Raw, &value) != nil {
		return ""
	}
	return CanonicalPermissionMode(value)
}

func PermissionModeSettings(root, repo string) ([]ModeSetting, error) {
	if root == "" {
		return nil, nil
	}
	data, err := SettingsJSON(root)
	if err != nil {
		return nil, err
	}
	var settings struct {
		Mode       json.RawMessage            `json:"permission_mode"`
		Workspaces map[string]json.RawMessage `json:"workspaces"`
	}
	if data != nil {
		if err := json.Unmarshal(data, &settings); err != nil {
			return nil, err
		}
	}
	path := filepath.Join(root, SettingsFile)
	global := ModeSetting{Raw: settings.Mode, Origin: "global", File: path}
	saved, err := savedPermissionMode(root)
	if err != nil {
		return nil, err
	}
	if saved != "" {
		global.Raw, _ = json.Marshal(saved)
		global.File = filepath.Join(root, ModeFile)
	}
	var layers []ModeSetting
	if global.Raw != nil {
		layers = append(layers, global)
	}
	if raw := settings.Workspaces[WorkspaceKey(settings.Workspaces, repo)]; repo != "" && raw != nil {
		var w struct {
			Mode json.RawMessage `json:"permission_mode"`
		}
		if err := json.Unmarshal(raw, &w); err != nil {
			return nil, err
		}
		if w.Mode != nil {
			layers = append(layers, ModeSetting{w.Mode, "workspace", path, repo})
		}
	}
	return layers, nil
}

func WorkspacePermissionMode(root, repo string) (string, error) {
	layers, err := PermissionModeSettings(root, repo)
	if err != nil {
		return "", err
	}
	mode := "auto"
	for _, layer := range layers {
		mode = layer.Mode()
		if mode == "" {
			return "", fmt.Errorf("invalid permission mode in %s (%s)", layer.File, layer.Origin)
		}
	}
	return mode, nil
}

func savedPermissionMode(root string) (string, error) {
	path := filepath.Join(root, ModeFile)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() || info.Size() > 32 {
		return "", fmt.Errorf("invalid permission mode file %s", path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	mode := strings.TrimSpace(string(data))
	if !ValidMode(mode) {
		return "", fmt.Errorf("invalid permission mode in %s", path)
	}
	return mode, nil
}

func SavePermissionMode(root, mode string) error {
	if !ValidMode(mode) {
		return fmt.Errorf("unknown permission mode %q", mode)
	}
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	return replaceFile(filepath.Join(root, ModeFile), []byte(mode+"\n"))
}
