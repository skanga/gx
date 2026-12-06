package profile

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"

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

func ConfiguredTheme(storage string) string {
	if name := os.Getenv("GX_THEME"); name != "" {
		return name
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
	switch strings.ToLower(ConfiguredTheme(storage)) {
	case "light", "dark", "fx-light", "fx-dark":
		return false
	}
	return true
}

// SyntaxPalette resolves the selected profile theme for terminal Markdown.
func SyntaxPalette(storage string, color bool, background *bool) syntax.Palette {
	return NamedPalette(storage, ConfiguredTheme(storage), color, background)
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
	if !filepath.IsLocal(name) || name == "." || !themeName.MatchString(name) {
		return fallback
	}
	capability := os.Getenv("COLORTERM")
	truecolor := strings.Contains(capability, "truecolor") || strings.Contains(capability, "24bit") || os.Getenv("TERM_PROGRAM") != "Apple_Terminal"
	if storage != "" {
		dir := filepath.Join(storage, "themes")
		p, err := readTheme(dir, name, truecolor)
		if err == nil {
			if p.Light == light {
				return p
			}
			if other := siblingTheme(name, light); other != "" {
				if sibling, err := readTheme(dir, other, truecolor); err == nil && sibling.Light == light {
					return sibling
				}
			}
			return fallback
		}
		if !errors.Is(err, fs.ErrNotExist) {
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

func readTheme(dir, name string, truecolor bool) (syntax.Palette, error) {
	path := filepath.Join(dir, name+".json")
	info, err := os.Lstat(path)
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
	data, err := os.ReadFile(path)
	if err != nil {
		return syntax.Palette{}, err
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
