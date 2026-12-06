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
		Theme string `json:"theme"`
	}
	err = json.Unmarshal(data, &settings)
	return settings.Theme, err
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
	case "light", "dark", "fx-light", "fx-dark":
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
	p, _ := resolvePalette(storage, name, color, background)
	return p
}

// StartupPalette returns a notice only when a configured theme is missing or
// broken. A theme for the opposite background deliberately uses built-in colors.
func StartupPalette(storage, name, source string, color bool, background *bool) (syntax.Palette, string) {
	p, err := resolvePalette(storage, name, color, background)
	if err == nil {
		return p, ""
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
	return p, fmt.Sprintf("theme: %s names %s, %s, so gx uses its own colors · %s", source, name, detail, fix)
}

var errThemeClash = errors.New("more than one mod has it")

func resolvePalette(storage, name string, color bool, background *bool) (syntax.Palette, error) {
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
	case "light", "fx-light":
		return syntax.Builtin(true), nil
	case "dark", "fx-dark":
		return syntax.Builtin(false), nil
	case "", "fx":
		return fallback, nil
	}
	if !filepath.IsLocal(name) || !ValidThemeName(name) {
		return fallback, fs.ErrNotExist
	}
	var clash bool
	truecolor := TerminalTruecolor()
	if storage != "" {
		src := themeSource{dir: filepath.Join(storage, "themes")}
		if p, err := src.variant(name, light, truecolor); err == nil {
			return p, nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return fallback, err
		}
		mods, release := modThemeFiles(storage, name)
		defer release()
		sources := mods[name]
		clash = len(sources) > 1
		if len(sources) == 1 {
			p, err := sources[0].variant(name, light, truecolor)
			if err != nil {
				return fallback, err
			}
			return p, nil
		}
	}
	if p, ok := syntax.ShippedPalette(name, light, truecolor); ok {
		return p, nil
	}
	if clash {
		return fallback, errThemeClash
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
	return syntax.Builtin(light), nil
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
