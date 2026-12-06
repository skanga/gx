package terminal

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gx/internal/gateway"
	"gx/internal/profile"
	"gx/internal/syntax"
)

func (t *Terminal) currentTheme() string {
	if t.themeName != "" {
		return t.themeName
	}
	return profile.ConfiguredTheme(t.Storage)
}

func (t *Terminal) currentPalette(color bool) syntax.Palette {
	if t.themePalette != nil {
		return *t.themePalette
	}
	return profile.SyntaxPalette(t.Storage, color, t.backgroundLight)
}

func (t *Terminal) displayPalette(original syntax.Palette) syntax.Palette {
	if t.themePalette != nil {
		return *t.themePalette
	}
	return original
}

func (t *Terminal) themeOptions() []slashCommand {
	options := profile.ThemeCatalog(t.Storage)
	rows := make([]slashCommand, 0, len(options))
	current := t.currentTheme()
	for _, item := range options {
		desc := item.Description
		if item.Name == current {
			desc += " · current"
		}
		rows = append(rows, slashCommand{name: item.Name, description: desc})
	}
	return rows
}

func (t *Terminal) themeCommand(args []string) {
	if len(args) == 0 {
		current := safeMarkdownText(t.currentTheme())
		if current == "fx" {
			current += " (follows the terminal)"
		}
		t.print("theme: " + current + " · choose " + profile.ThemeChoices(profile.ThemeCatalog(t.Storage)) + "\n")
		return
	}
	if len(args) != 1 {
		t.print("usage: /theme [name]\n")
		return
	}
	name, _, err := profile.SetTheme(t.Storage, args[0])
	if err != nil {
		t.print(err.Error() + "\n")
		return
	}
	var files profile.ThemeFiles
	palette, _ := profile.ReadThemePalette(t.Storage, name, "settings.json", t.colorEnabled(), t.backgroundLight, &files, "")
	t.themeFiles = files
	t.applyTheme(name, palette)
	if env := os.Getenv("GX_THEME"); env != "" {
		t.print("theme: GX_THEME=" + strconv.QuoteToASCII(env) + " takes precedence on the next launch\n")
	}
	if os.Getenv("NO_COLOR") != "" {
		t.print("theme: NO_COLOR is set, so gx shows no colors\n")
	}
	t.print("theme: " + name + "\n")
}

// refreshTheme runs on the terminal event loop. Keep observing the active
// files if a different requested theme fails to load.
func (t *Terminal) refreshTheme() bool {
	source := "GX_THEME"
	if os.Getenv("GX_THEME") == "" {
		source = "settings.json"
		if t.themeSettings.Changed() {
			t.themeSettings.Watch(filepath.Join(t.Storage, profile.SettingsFile))
			name := profile.ConfiguredTheme(t.Storage)
			if name != t.themeName {
				var files profile.ThemeFiles
				p, notice := profile.ReadThemePalette(t.Storage, name, source, t.colorEnabled(), t.backgroundLight, &files, t.themeShown)
				if notice != "" {
					t.print(gateway.SafeLine(notice) + "\n")
				} else {
					t.themeFiles = files
					t.applyTheme(name, p)
					t.print("theme: " + gateway.SafeLine(name) + " · from settings.json\n")
					return true
				}
			}
		}
	}
	if !t.themeFiles.Changed() {
		return false
	}
	var files profile.ThemeFiles
	p, notice := profile.ReadThemePalette(t.Storage, t.themeName, source, t.colorEnabled(), t.backgroundLight, &files, t.themeShown)
	t.themeFiles = files
	if notice != "" {
		t.print(gateway.SafeLine(notice) + "\n")
		return false
	}
	t.applyTheme(t.themeName, p)
	return true
}

func (t *Terminal) applyTheme(name string, palette syntax.Palette) {
	t.mu.Lock()
	t.themeShown = name
	t.themeName, t.themePalette = name, &palette
	if t.assistantStream != nil {
		t.assistantStream.renderer.palette = palette
	}
	if t.raw && t.display.width > 0 && t.display.height > 1 {
		t.repaintTranscriptLocked(t.display.width, t.display.height, strings.Count(t.frame, "\n")+1, nil)
	}
	t.mu.Unlock()
}
