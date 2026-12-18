package terminal

import (
	"context"
	"errors"
	"io/fs"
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

func (t *Terminal) menuTheme() string {
	if t.themePalette == nil {
		return t.currentTheme()
	}
	return t.themeShown
}

// Only the input loop owns the snapshot. A command typed during a scan
// requests one follow-up pass to pick up files added since it began.
type liveThemeCatalog struct {
	scanner         profile.ThemeScanner
	cancel          context.CancelFunc
	options         []profile.ThemeOption
	result          <-chan []profile.ThemeOption
	onTheme, rescan bool
}

func (l *liveThemeCatalog) request(storage string) {
	if l.result != nil {
		l.rescan = true
		return
	}
	done := make(chan []profile.ThemeOption, 1)
	ctx, cancel := context.WithCancel(context.Background())
	l.cancel, l.result = cancel, done
	go func() { done <- l.scanner.Scan(ctx, storage) }()
}

func (l *liveThemeCatalog) close() {
	if l.result != nil {
		l.cancel()
		<-l.result
		l.result = nil
	}
}

func (l *liveThemeCatalog) observe(storage string, text []rune) {
	for len(text) > 0 && (text[0] == ' ' || text[0] == '\t') {
		text = text[1:]
	}
	const command = "/theme"
	on := len(text) >= len(command) && string(text[:len(command)]) == command && (len(text) == len(command) || text[len(command)] == ' ')
	if on && !l.onTheme {
		l.request(storage)
	}
	l.onTheme = on
}

func (l *liveThemeCatalog) receive(storage string, options []profile.ThemeOption) {
	l.cancel()
	l.options, l.result, l.cancel = options, nil, nil
	if l.rescan {
		l.rescan = false
		l.request(storage)
	}
}

func (t *Terminal) availableThemes() []profile.ThemeOption {
	if t.themes.options != nil {
		return t.themes.options
	}
	return profile.ThemeCatalog(t.Storage)
}

func (t *Terminal) themeOptions() []slashCommand {
	return themeMenuRows(t.availableThemes(), t.menuTheme())
}

func (c *composer) refreshThemeMenu(options []profile.ThemeOption, current string) bool {
	if c.slash.command != "/theme" {
		return false
	}
	c.slash.themeRows = themeMenuRows(options, current)
	return c.refreshSlashMenu()
}

func themeMenuRows(options []profile.ThemeOption, current string) []slashCommand {
	rows := make([]slashCommand, 0, len(options))
	// Keep broken files discoverable after all usable themes.
	for _, invalid := range []bool{false, true} {
		for _, item := range options {
			if item.Invalid != invalid {
				continue
			}
			desc := item.Description
			if !item.Invalid && item.Name == current {
				desc += " · current"
			}
			rows = append(rows, slashCommand{name: item.Name, description: desc})
		}
	}
	return rows
}

func (t *Terminal) themeCommand(args []string) {
	if len(args) == 0 {
		current := safeMarkdownText(t.currentTheme())
		if t.themePalette != nil && t.themeShown == "" {
			current += " does not load, so gx uses its own colors"
		} else if current == "fx" {
			current += " (follows the terminal)"
		}
		message := "theme: " + current + " · choose " + profile.ThemeChoices(t.availableThemes())
		if os.Getenv("NO_COLOR") != "" {
			message += " · NO_COLOR is set, so gx shows no colors"
		}
		t.print(message + "\n")
		return
	}
	if len(args) != 1 {
		t.print("usage: /theme [name]\n")
		return
	}
	selected, err := profile.SelectTheme(t.Storage, args[0], t.backgroundLight)
	if err != nil {
		message := ""
		if errors.Is(err, fs.ErrNotExist) {
			message = "no theme named " + args[0] + "; choose " + profile.ThemeChoices(t.availableThemes())
		} else {
			outcome := "gx uses its own colors"
			if t.themeShown != "" {
				outcome = "gx keeps " + t.themeShown
			}
			message = err.Error() + ", so " + outcome + " · fix the file, or pick another with /theme"
		}
		t.print(gateway.SafeLine(message) + "\n")
		return
	}
	name := selected.Name
	palette := selected.Palette
	if !t.colorEnabled() {
		palette = syntax.Palette{}
	}
	t.themeFiles = selected.Files
	shown := name
	if selected.OtherMode {
		shown = ""
	}
	t.applyTheme(name, shown, palette)
	if _, err := selected.Save(t.Storage); err != nil {
		t.print("theme: " + gateway.SafeLine(err.Error()) + "\n")
	}
	if env := os.Getenv("GX_THEME"); env != "" {
		t.print("theme: GX_THEME=" + strconv.QuoteToASCII(env) + " takes precedence on the next launch\n")
	}
	if os.Getenv("NO_COLOR") != "" {
		t.print("theme: NO_COLOR is set, so gx shows no colors\n")
	}
	if selected.OtherMode {
		mode := "dark"
		if selected.Palette.Light {
			mode = "light"
		}
		t.print("theme: " + name + " · not a " + mode + " theme, so gx shows its own colors in this " + mode + " terminal\n")
	} else {
		t.print("theme: " + name + "\n")
	}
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
				p, shown, notice := profile.ReadThemePalette(t.Storage, name, source, t.colorEnabled(), t.backgroundLight, &files, t.themeShown)
				if notice != "" {
					t.print(gateway.SafeLine(notice) + "\n")
				} else {
					t.themeFiles = files
					t.applyTheme(name, shown, p)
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
	p, shown, notice := profile.ReadThemePalette(t.Storage, t.themeName, source, t.colorEnabled(), t.backgroundLight, &files, t.themeShown)
	t.themeFiles = files
	if notice != "" {
		t.print(gateway.SafeLine(notice) + "\n")
		return false
	}
	t.applyTheme(t.themeName, shown, p)
	return true
}

func (t *Terminal) applyTheme(name, shown string, palette syntax.Palette) {
	t.mu.Lock()
	t.themeShown = shown
	t.themeName, t.themePalette = name, &palette
	if t.assistantStream != nil {
		t.assistantStream.renderer.palette = palette
	}
	t.repaintThemeLocked()
	t.mu.Unlock()
}

func (t *Terminal) repaintThemeLocked() {
	if t.viewerOpen {
		t.viewerThemeChanged = true
	} else if t.raw && t.display.width > 0 && t.display.height > 1 {
		t.repaintTranscriptLocked(t.display.width, t.display.height, strings.Count(t.frame, "\n")+1, nil)
	}
}
