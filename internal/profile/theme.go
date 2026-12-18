package profile

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gx/internal/safepath"
	"gx/internal/syntax"
)

func SavedTheme(storage string) (string, error) {
	data, err := SettingsJSON(storage)
	if err != nil || data == nil {
		return "", err
	}
	var settings struct {
		Theme      json.RawMessage
		Workspaces map[string]json.RawMessage
	}
	if err := json.Unmarshal(data, &settings); err != nil {
		return "", err
	}
	var name string
	_ = json.Unmarshal(settings.Theme, &name)
	if len(settings.Workspaces) > 0 {
		repo, err := currentWorkspace()
		if err != nil {
			return "", err
		}
		var local struct{ Theme string }
		if raw := settings.Workspaces[WorkspaceKey(settings.Workspaces, repo)]; raw != nil && json.Unmarshal(raw, &local) == nil && local.Theme != "" {
			name = local.Theme
		}
	}
	return name, nil
}

func ValidThemeName(name string) bool {
	return name != "." && name != ".." && themeName.MatchString(name)
}

func ConfiguredTheme(storage string) string { name, _ := RequestTheme(storage, ""); return name }

func RequestTheme(storage, override string) (name, source string) {
	if name := os.Getenv("GX_THEME"); name != "" {
		return name, "GX_THEME"
	}
	if override != "" {
		return override, "--config"
	}
	if storage != "" {
		if name, _ := SavedTheme(storage); name != "" {
			return name, "settings.json"
		}
	}
	return "fx", "settings.json"
}

// ThemeFollowsBackground reports whether terminal detection can affect the palette.
func ThemeFollowsBackground(storage string) bool {
	return NamedThemeFollowsBackground(ConfiguredTheme(storage))
}

func NamedThemeFollowsBackground(name string) bool {
	switch strings.ToLower(name) {
	case "light", "dark":
		return false
	}
	return true
}

// SyntaxPalette resolves the selected profile theme for terminal Markdown.
func SyntaxPalette(storage string, color bool, background *bool) syntax.Palette {
	return NamedPalette(storage, ConfiguredTheme(storage), color, background)
}

func TerminalTruecolor() bool {
	capability := os.Getenv("COLORTERM")
	return strings.Contains(capability, "truecolor") || strings.Contains(capability, "24bit") || os.Getenv("TERM_PROGRAM") != "Apple_Terminal"
}

func NamedPalette(storage, name string, color bool, background *bool) syntax.Palette {
	p, _ := resolvePalette(storage, name, color, background, nil)
	return p
}

// StartupPalette returns a notice only when a configured theme is missing or
// broken. A theme for the opposite background deliberately uses built-in colors.
func StartupPalette(storage, name, source string, color bool, background *bool) (syntax.Palette, string) {
	p, _, notice := ReadThemePalette(storage, name, source, color, background, nil, "")
	return p, notice
}

// ReadThemePalette returns the palette, the name it displays (empty for a
// fallback), and a diagnostic. It records files for live reload. kept is
// the displayed theme when a replacement fails, or empty at startup.
func ReadThemePalette(storage, name, source string, color bool, background *bool, files *ThemeFiles, kept string) (syntax.Palette, string, string) {
	p, err := resolvePalette(storage, name, color, background, files)
	if err == nil {
		return p, name, ""
	}
	if errors.Is(err, errThemeOtherMode) {
		return p, "", ""
	}
	if kept != "" && kept == name {
		reason := err.Error()
		if errors.Is(err, fs.ErrNotExist) {
			reason = name + "'s file is gone"
		}
		return p, "", fmt.Sprintf("theme: %s, so gx keeps %s's colors · fix the file, or pick another with /theme", reason, kept)
	}
	detail := "but " + err.Error()
	fix := "fix the file, or pick another with /theme"
	if errors.Is(err, fs.ErrNotExist) {
		detail = "which this gx doesn't have"
		fix = "pick one with /theme, or run gx config set theme fx"
	} else if errors.Is(err, errThemeClash) {
		fix = "pick another with /theme"
	}
	if source == "GX_THEME" {
		fix = "unset GX_THEME, or set it to a theme /theme lists"
		if !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, errThemeClash) {
			fix = "fix the file, or unset GX_THEME"
		}
	} else if source == "--config" {
		fix = "choose another theme with --config theme=<name>"
	}
	outcome := "gx uses its own colors"
	if kept != "" {
		outcome = "gx keeps " + kept
	}
	return p, "", fmt.Sprintf("theme: %s names %s, %s, so %s · %s", source, name, detail, outcome, fix)
}

var errThemeOtherMode = errors.New("theme is for the other terminal background")
var errThemeClash = errors.New("more than one mod has it")

// ThemeFiles stores a snapshot before the corresponding reads, so an edit
// during resolution will be picked up by the next poll.
type ThemeFiles map[string]os.FileInfo

func (f *ThemeFiles) Watch(path string) {
	if f == nil {
		return
	}
	if *f == nil {
		*f = make(ThemeFiles)
	}
	(*f)[path], _ = os.Stat(path)
}

func sameThemeFile(a, b os.FileInfo) bool {
	return os.SameFile(a, b) && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime()) && a.Mode() == b.Mode() && shortcutChangeTime(a) == shortcutChangeTime(b)
}

func (f ThemeFiles) Changed() bool {
	for path, old := range f {
		now, _ := os.Stat(path)
		if old == nil || now == nil {
			if old != now {
				return true
			}
		} else if !sameThemeFile(old, now) {
			return true
		}
	}
	return false
}

func (f *ThemeFiles) watchVariants(dir, name string, light bool) {
	if f == nil {
		return
	}
	f.Watch(filepath.Join(dir, name+".json"))
	if sibling := siblingTheme(name, light); sibling != "" {
		f.Watch(filepath.Join(dir, sibling+".json"))
	}
}

func resolvePalette(storage, name string, color bool, background *bool, files *ThemeFiles) (syntax.Palette, error) {
	if !color {
		return syntax.Palette{}, nil
	}
	light := lightBackground(os.Getenv("COLORFGBG"))
	if background != nil {
		light = *background
	}
	fallback := syntax.Builtin(light)
	switch strings.ToLower(name) {
	case "off":
		p := syntax.Off()
		p.Light = light
		return p, nil
	case "light":
		return syntax.Builtin(true), nil
	case "dark":
		return syntax.Builtin(false), nil
	case "", "fx":
		return fallback, nil
	}
	if !filepath.IsLocal(name) || !ValidThemeName(name) {
		return fallback, fs.ErrNotExist
	}
	var clash error
	truecolor := TerminalTruecolor()
	if storage != "" {
		src := themeSource{dir: filepath.Join(storage, "themes")}
		files.watchVariants(src.dir, name, light)
		if p, err := src.variant(name, light, truecolor); err == nil || errors.Is(err, errThemeOtherMode) {
			return p, err
		} else if !errors.Is(err, fs.ErrNotExist) {
			return fallback, err
		}
		mods, release := modThemeFiles(storage, name)
		defer release()
		sources := mods[name]
		if len(sources) > 1 {
			owners := make([]string, 0, len(sources))
			for _, src := range sources {
				owners = append(owners, src.mod)
			}
			clash = fmt.Errorf("%w (%s)", errThemeClash, strings.Join(owners, ", "))
		}
		if len(sources) == 1 {
			files.watchVariants(filepath.Join(storage, "mods", sources[0].mod, "themes"), name, light)
			p, err := sources[0].variant(name, light, truecolor)
			if err != nil && !errors.Is(err, errThemeOtherMode) {
				return fallback, err
			}
			return p, err
		}
	}
	if p, ok := syntax.ShippedPalette(name, light, truecolor); ok {
		return p, nil
	}
	if clash != nil {
		return fallback, clash
	}
	return fallback, fs.ErrNotExist
}

func lightBackground(value string) bool {
	i := strings.LastIndexByte(value, ';')
	if i < 0 {
		return false
	}
	background, err := strconv.ParseUint(value[i+1:], 10, 8)
	return err == nil && background >= 8
}

func siblingTheme(name string, light bool) string {
	from, to := "light", "dark"
	if light {
		from, to = "dark", "light"
	}
	start := len(name) - len(from)
	if start < 2 || !strings.ContainsRune("-_", rune(name[start-1])) || !strings.EqualFold(name[start:], from) {
		return ""
	}
	if name[start] >= 'A' && name[start] <= 'Z' {
		to = strings.ToUpper(to[:1]) + to[1:]
	}
	return name[:start] + to
}

var errThemeJSON = errors.New("not valid JSON")

type themeSource struct{ dir, mod string }

func (src themeSource) variant(name string, light, truecolor bool) (syntax.Palette, error) {
	p, err := src.read(name, truecolor)
	if err != nil {
		return p, src.readProblem(name, err)
	}
	if p.Light == light {
		return p, nil
	}
	if sibling := siblingTheme(name, light); sibling != "" {
		if p, err := src.read(sibling, truecolor); err == nil && p.Light == light {
			return p, nil
		} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return p, src.readProblem(sibling, err)
		}
	}
	// An existing source owns both variants, even when its sibling is absent.
	return syntax.Builtin(light), errThemeOtherMode
}

var (
	errThemeSize = errors.New("is over 1 MB")
	errThemeFile = errors.New("is not a file")
	errThemeLink = errors.New("links to a file that is gone")
)

func (src themeSource) readProblem(name string, err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return err
	}
	file := filepath.Join(src.dir, name+".json")
	if src.mod != "" {
		file = "mod " + src.mod + "'s " + name + ".json"
	}
	reason := "can't be read"
	switch {
	case errors.Is(err, errThemeJSON):
		reason = "is not valid JSON"
	case errors.Is(err, fs.ErrInvalid):
		reason = "is not a theme gx can read"
	case errors.Is(err, errThemeSize), errors.Is(err, errThemeFile), errors.Is(err, errThemeLink):
		reason = err.Error()
	}
	return fmt.Errorf("%s %s", file, reason)
}

func (src themeSource) read(name string, truecolor bool) (syntax.Palette, error) {
	path := filepath.Join(src.dir, name+".json")
	var f *os.File
	var err error
	if src.mod != "" {
		f, err = safepath.Open(path, false)
	} else {
		var info os.FileInfo
		info, err = os.Lstat(path)
		if err != nil {
			return syntax.Palette{}, err
		}
		if info.Mode()&os.ModeSymlink != 0 {
			info, err = os.Stat(path)
			if errors.Is(err, fs.ErrNotExist) {
				return syntax.Palette{}, errThemeLink
			}
			if err != nil {
				return syntax.Palette{}, err
			}
		}
		if !info.Mode().IsRegular() {
			return syntax.Palette{}, errThemeFile
		}
		if info.Size() > 1<<20 {
			return syntax.Palette{}, errThemeSize
		}
		f, err = os.Open(path)
	}
	if err != nil {
		return syntax.Palette{}, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if err != nil {
		return syntax.Palette{}, err
	}
	if len(data) > 1<<20 {
		return syntax.Palette{}, errThemeSize
	}
	p, ok := syntax.ParsePalette(data, truecolor)
	if !ok {
		if !json.Valid(data) {
			return syntax.Palette{}, errThemeJSON
		}
		return syntax.Palette{}, fs.ErrInvalid
	}
	return p, nil
}
