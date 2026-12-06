package profile

import (
	"encoding/json"
	"errors"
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

func ConfiguredTheme(storage string) string { return RequestTheme(storage, "") }

func RequestTheme(storage, override string) string {
	if name := os.Getenv("GX_THEME"); name != "" {
		return name
	}
	if override != "" {
		return override
	}
	if storage != "" {
		if name, _ := SavedTheme(storage); name != "" {
			return name
		}
	}
	return "fx"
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
	if !color {
		return syntax.Palette{}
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
		return p
	case "light", "fx-light":
		return syntax.Builtin(true)
	case "dark", "fx-dark":
		return syntax.Builtin(false)
	case "", "fx":
		return fallback
	}
	if !filepath.IsLocal(name) || !ValidThemeName(name) {
		return fallback
	}
	truecolor := TerminalTruecolor()
	if storage != "" {
		src := themeSource{dir: filepath.Join(storage, "themes")}
		if p, err := src.variant(name, light, truecolor); err == nil {
			return p
		} else if !errors.Is(err, fs.ErrNotExist) {
			return fallback
		}
		mods, release := modThemeFiles(storage, name)
		defer release()
		if sources := mods[name]; len(sources) == 1 {
			if p, err := sources[0].variant(name, light, truecolor); err == nil {
				return p
			}
			return fallback
		}
	}
	if p, ok := syntax.ShippedPalette(name, light, truecolor); ok {
		return p
	}
	return fallback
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
	if err != nil || p.Light == light {
		return p, err
	}
	if sibling := siblingTheme(name, light); sibling != "" {
		if p, err := src.read(sibling, truecolor); err == nil && p.Light == light {
			return p, nil
		}
	}
	// An existing source owns both variants, even when its sibling is absent.
	return syntax.Builtin(light), nil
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
			if err != nil {
				return syntax.Palette{}, fs.ErrInvalid
			}
		}
		if !info.Mode().IsRegular() || info.Size() > 1<<20 {
			return syntax.Palette{}, fs.ErrInvalid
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
		return syntax.Palette{}, fs.ErrInvalid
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
