// Package profile stores user-selected gx preferences.
package profile

import (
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
	path := filepath.Join(root, ModeFile)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "auto", nil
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
