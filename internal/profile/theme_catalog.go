package profile

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gx/internal/model"
	"gx/internal/safepath"
	"gx/internal/syntax"
)

type ThemeOption struct {
	Name, Description string
	Invalid           bool
	Diagnostic        string
	ModClash          string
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

// BuiltinThemes supplies completion rows before the first profile scan finishes.
func BuiltinThemes() []ThemeOption { return slices.Clone(standardThemes) }

// BuiltinThemeNames lists choices that do not require reading a profile.
func BuiltinThemeNames() []string {
	names := make([]string, 0, len(standardThemes))
	for _, theme := range standardThemes {
		names = append(names, theme.Name)
	}
	return names
}

func themeFileName(file string) (string, bool) {
	name, ok := strings.CutSuffix(file, ".json")
	return name, ok && name != ""
}

func themeNameProblem(name string) string {
	if !ValidThemeName(name) || !filepath.IsLocal(name) {
		return "has a name /theme can't take"
	}
	switch strings.ToLower(name) {
	case "off", "fx", "light", "dark":
		return "has a name gx keeps for its own values"
	}
	return ""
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
	if problem := themeNameProblem(name); problem != "" {
		safe := model.SafeTitleText(name, 1024)
		return ThemeOption{Name: safe, Invalid: true, Description: label + " " + problem, Diagnostic: safe + ".json: " + label + " " + problem}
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

type themeInspection struct {
	info   os.FileInfo
	option ThemeOption
}

// ThemeScanner retains just the previous scan. Calls must be sequential.
type ThemeScanner struct{ previous map[string]themeInspection }

func (s *ThemeScanner) inspect(next map[string]themeInspection, src themeSource, name string) ThemeOption {
	if themeNameProblem(name) != "" {
		return src.option(name)
	}
	path := filepath.Join(src.dir, name+".json")
	// User themes can follow links. A mod's linked file must still go through
	// the pinned source's no-follow check, even if it points at a cached file.
	stat := os.Stat
	if src.mod != "" {
		stat = os.Lstat
	}
	info, err := stat(path)
	if err != nil || !info.Mode().IsRegular() {
		return src.option(name)
	}
	entry, ok := s.previous[path]
	if !ok || !sameThemeFile(entry.info, info) {
		entry = themeInspection{info, src.option(name)}
	}
	next[path] = entry
	return entry.option
}

func ThemeCatalog(storage string) []ThemeOption {
	var scanner ThemeScanner
	return scanner.Scan(context.Background(), storage)
}

func sortThemeFiles(items []ThemeOption) {
	slices.SortFunc(items, func(a, b ThemeOption) int {
		if order := strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)); order != 0 {
			return order
		}
		return strings.Compare(a.Name, b.Name)
	})
}

func (s *ThemeScanner) Scan(ctx context.Context, storage string) []ThemeOption {
	next := make(map[string]themeInspection)
	user := themeSource{dir: filepath.Join(storage, "themes")}
	files, _ := os.ReadDir(user.dir)
	var personal []ThemeOption
	seen := make(map[string]bool)
	for _, file := range files {
		if ctx.Err() != nil {
			return nil
		}
		if name, ok := themeFileName(file.Name()); ok {
			personal = append(personal, s.inspect(next, user, name))
			seen[name] = true
			if len(personal) == 500 {
				break
			}
		}
	}
	sortThemeFiles(personal)
	var options []ThemeOption
	shipped := make(map[string]int)
	for _, item := range standardThemes {
		if themeNameProblem(item.Name) == "" {
			if seen[item.Name] {
				continue
			}
			shipped[item.Name] = len(options)
		}
		options = append(options, item)
	}
	options = append(options, personal...)
	if ctx.Err() != nil {
		return nil
	}
	mods, release := modThemeFiles(storage, "")
	defer release()
	byMod := make(map[string][]ThemeOption)
	var owners []string
	for name, sources := range mods {
		if ctx.Err() != nil {
			return nil
		}
		if seen[name] {
			continue
		}
		src := sources[0]
		var item ThemeOption
		index, builtin := shipped[name]
		if len(sources) == 1 || themeNameProblem(name) != "" {
			item = s.inspect(next, src, name)
		} else {
			var labels []string
			for _, source := range sources {
				labels = append(labels, source.mod)
			}
			detail := fmt.Sprintf("theme '%s' is defined by multiple mods (%s)", name, strings.Join(labels, ", "))
			if builtin {
				options[index].ModClash = detail
				options[index].Diagnostic = detail + "; using the bundled theme"
				continue
			}
			item = ThemeOption{Name: name, Invalid: true, Description: detail, Diagnostic: detail, ModClash: detail}
		}
		if builtin {
			options[index] = item
			continue
		}
		if byMod[src.mod] == nil {
			owners = append(owners, src.mod)
		}
		byMod[src.mod] = append(byMod[src.mod], item)
	}
	slices.Sort(owners)
	for _, owner := range owners {
		sortThemeFiles(byMod[owner])
		options = append(options, byMod[owner]...)
	}
	s.previous = next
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

// ThemeSelection holds the exact palette validated for the caller's background.
type ThemeSelection struct {
	Name      string
	Palette   syntax.Palette
	Files     ThemeFiles
	OtherMode bool
}

func SelectTheme(storage, name string, background *bool) (ThemeSelection, error) {
	switch strings.ToLower(name) {
	case "off", "fx", "light", "dark":
		name = strings.ToLower(name)
	case "":
		return ThemeSelection{}, fs.ErrNotExist
	}
	selected := ThemeSelection{Name: name}
	palette, err := resolvePalette(storage, name, true, background, &selected.Files)
	selected.Palette = palette
	selected.OtherMode = errors.Is(err, errThemeOtherMode)
	if selected.OtherMode {
		err = nil
	}
	return selected, err
}

func SetTheme(storage, name string) (string, bool, error) {
	var selected ThemeSelection
	if name != "" {
		dark := false
		var err error
		selected, err = SelectTheme(storage, name, &dark)
		if errors.Is(err, fs.ErrNotExist) {
			return "", false, fmt.Errorf("invalid value for theme: %s (use %s)", name, ThemeChoices(ThemeCatalog(storage)))
		}
		if err != nil {
			return "", false, fmt.Errorf("invalid value for theme: %s (%w; fix the file, or use another theme)", name, err)
		}
	}
	changed, err := selected.Save(storage)
	return selected.Name, changed, err
}

func (theme ThemeSelection) Save(storage string) (bool, error) {
	name := theme.Name
	return editSettings(storage, nil, name != "", func(settings map[string]any) (bool, error) {
		cleared := removeWorkspaceOverrides("theme", settings)
		old, exists := settings["theme"]
		if name == "" {
			delete(settings, "theme")
			return exists || cleared, nil
		}
		settings["theme"] = name
		return old != name || cleared, nil
	})
}
