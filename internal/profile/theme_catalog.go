package profile

import (
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gx/internal/safepath"
)

type ThemeOption struct {
	Name, Description string
	Invalid           bool
	Diagnostic        string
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

func themeFileName(file string) (string, bool) {
	name, ok := strings.CutSuffix(file, ".json")
	if !ok || !themeName.MatchString(name) || !filepath.IsLocal(name) || name == "." {
		return "", false
	}
	switch strings.ToLower(name) {
	case "off", "fx", "light", "dark", "fx-light", "fx-dark":
		return "", false
	}
	return name, true
}

// Keep each relevant store version pinned until its files have been inspected.
func modThemeFiles(storage, only string) (map[string][]themeSource, func()) {
	found := map[string][]themeSource{}
	release := pinModEntries(storage, func(mod PinnedMod) bool {
		src := themeSource{filepath.Join(mod.Path, "themes"), mod.Name}
		dir, err := safepath.Open(src.dir, true)
		if err != nil {
			return false
		}
		defer dir.Close()
		if only != "" {
			if _, err := os.Lstat(filepath.Join(src.dir, only+".json")); err != nil {
				return false
			}
			found[only] = append(found[only], src)
			return true
		}
		names, err := dir.Readdirnames(-1)
		if err != nil {
			return false
		}
		slices.Sort(names)
		count := 0
		for _, file := range names {
			if name, ok := themeFileName(file); ok {
				found[name] = append(found[name], src)
				count++
				if count == 500 {
					break
				}
			}
		}
		return count > 0
	})
	return found, release
}

func (src themeSource) option(name string) ThemeOption {
	label := "your file"
	if src.mod != "" {
		label = "mod " + src.mod
	}
	item := ThemeOption{Name: name, Description: label + ", dark"}
	p, err := src.read(name, true)
	if err != nil {
		item.Invalid = true
		item.Description = label + " could not be loaded"
		if errors.Is(err, errThemeJSON) {
			item.Description = label + " is not valid JSON"
		}
		item.Diagnostic = filepath.Join(src.dir, name+".json") + ": " + item.Description
	} else if p.Light {
		item.Description = label + ", light"
	}
	return item
}

func ThemeCatalog(storage string) []ThemeOption {
	user := themeSource{dir: filepath.Join(storage, "themes")}
	files, _ := os.ReadDir(user.dir)
	custom := map[string]ThemeOption{}
	for _, file := range files {
		if name, ok := themeFileName(file.Name()); ok {
			custom[name] = user.option(name)
			if len(custom) == 500 {
				break
			}
		}
	}
	mods, release := modThemeFiles(storage, "")
	defer release()
	clashes := map[string]string{}
	for name, sources := range mods {
		if _, ok := custom[name]; ok {
			continue
		}
		if len(sources) == 1 {
			custom[name] = sources[0].option(name)
			continue
		}
		owners := make([]string, 0, len(sources))
		for _, src := range sources {
			owners = append(owners, src.mod)
		}
		detail := fmt.Sprintf("theme '%s' is defined by multiple mods (%s)", name, strings.Join(owners, ", "))
		clashes[name] = detail
		custom[name] = ThemeOption{Name: name, Invalid: true, Description: detail, Diagnostic: detail}
	}
	options := make([]ThemeOption, 0, len(standardThemes)+len(custom))
	for _, item := range standardThemes {
		if detail, ok := clashes[item.Name]; ok {
			item.Diagnostic = detail + "; using the bundled theme"
			delete(custom, item.Name)
		} else if _, overridden := custom[item.Name]; overridden {
			continue
		}
		options = append(options, item)
	}
	for _, name := range slices.Sorted(maps.Keys(custom)) {
		options = append(options, custom[name])
	}
	return options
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
