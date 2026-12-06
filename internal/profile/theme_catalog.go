package profile

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

type ThemeOption struct {
	Name, Description string
	Invalid           bool
}

var standardThemes = []ThemeOption{
	{Name: "off", Description: "the terminal's own colors"},
	{Name: "fx", Description: "gx's own colors, the default"},
	{Name: "light", Description: "always use the light palette"},
	{Name: "dark", Description: "always use the dark palette"},
	{Name: "geist", Description: "grays and teal, only colors from the Geist palette"},
	{Name: "breadbin", Description: "light blue and lavender, like an 8-bit home computer"},
	{Name: "dotmatrix", Description: "olive greens, like a handheld game screen"},
	{Name: "beige", Description: "cream, brown, and olive, like a beige PC"},
}

func ThemeCatalog(storage string) []ThemeOption {
	dir := filepath.Join(storage, "themes")
	files, _ := os.ReadDir(dir)
	local := make([]ThemeOption, 0)
	overrides := make(map[string]bool)
	for _, file := range files {
		name, ok := strings.CutSuffix(file.Name(), ".json")
		if !ok || !themeName.MatchString(name) || !filepath.IsLocal(name) || name == "." {
			continue
		}
		switch strings.ToLower(name) {
		case "off", "fx", "light", "dark", "fx-light", "fx-dark":
			continue
		}
		item := ThemeOption{Name: name, Description: "your file, dark"}
		p, err := readTheme(dir, name, true)
		if err != nil {
			item.Invalid = true
			item.Description = "your file could not be loaded"
			if errors.Is(err, errThemeJSON) {
				item.Description = "your file is not valid JSON"
			}
		} else if p.Light {
			item.Description = "your file, light"
		}
		local = append(local, item)
		overrides[name] = true
		if len(local) >= 500 {
			break
		}
	}
	options := make([]ThemeOption, 0, len(standardThemes)+len(local))
	for _, item := range standardThemes {
		if !overrides[item.Name] {
			options = append(options, item)
		}
	}
	return append(options, local...)
}

func ThemeChoices(options []ThemeOption) string {
	var names []string
	for _, option := range options {
		if !option.Invalid {
			names = append(names, option.Name)
		}
	}
	if len(names) < 2 {
		return strings.Join(names, "")
	}
	return strings.Join(names[:len(names)-1], ", ") + ", or " + names[len(names)-1]
}

func SetTheme(storage, name string) (string, bool, error) {
	if name != "" {
		switch strings.ToLower(name) {
		case "off", "fx", "light", "dark":
			name = strings.ToLower(name)
		}
		options := ThemeCatalog(storage)
		found := false
		for _, item := range options {
			if item.Name == name {
				if item.Invalid {
					return "", false, fmt.Errorf("theme %s: %s", name, item.Description)
				}
				found = true
				break
			}
		}
		if !found {
			return "", false, fmt.Errorf("no theme named %q; choose %s", name, ThemeChoices(options))
		}
	}
	changed, err := editSettings(storage, nil, name != "", func(settings map[string]any) (bool, error) {
		old, exists := settings["theme"]
		if name == "" {
			delete(settings, "theme")
			return exists, nil
		}
		settings["theme"] = name
		return old != name, nil
	})
	return name, changed, err
}
