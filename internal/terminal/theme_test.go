package terminal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/profile"
)

func TestThemeMenuBrokenSelectionAndRepair(t *testing.T) {
	term := Terminal{Storage: t.TempDir(), themeName: "amber"}
	dir := filepath.Join(term.Storage, "themes")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, content string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	const valid = `{"type":"dark","syntax":{"keyword":"#abc"}}`
	write("amber", "{")
	write("azure", valid)
	c := composer{themeOptions: term.themeOptions}
	c.set("/theme a")
	check := func(first, second string, current bool) {
		t.Helper()

		var names []string
		for _, row := range c.slash.items {
			if row.name == "amber" || row.name == "azure" {
				names = append(names, row.name)
				if strings.Contains(row.description, "· current") != (current && row.name == "amber") {
					t.Errorf("unexpected theme marker on %s: %s", row.name, row.description)
				}
			}
		}
		if len(names) != 2 || names[0] != first || names[1] != second {
			t.Errorf("got %v, want %s then %s", names, first, second)
		}
	}
	c.slash.update(&c)
	check("azure", "amber", false)
	refresh := func() bool { return c.refreshThemeMenu(profile.ThemeCatalog(term.Storage), term.currentTheme()) }
	if refresh() {
		t.Fatal("unchanged menu redrawn")
	}
	write("amber", valid)
	if !refresh() || c.slash.selectedCompletion().name != "azure" {
		t.Fatal("repair should preserve selection across reordering")
	}
	check("amber", "azure", true)
	c.set("/theme zed")
	c.slash.update(&c)
	write("zed", valid)
	if !refresh() || len(c.slash.items) != 1 || c.slash.items[0].name != "zed" {
		t.Fatal("new file did not appear")
	}
	if err := os.Remove(filepath.Join(dir, "zed.json")); err != nil {
		t.Fatal(err)
	}
	if !refresh() || len(c.slash.items) != 0 {
		t.Fatal("deleted file still visible")
	}
	c.set("/sound ")
	c.slash.update(&c)
	if refresh() || c.slash.command != "/sound" {
		t.Fatal("late scan replaced another menu")
	}
}

// Ported from fx/tests/e2e/tui-slash-menu.test.ts.
func TestThemeCurrentMarkerFollowsTerminalMode(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("TERM", "xterm-256color")
	t.Setenv("GX_THEME", "pair-dark")
	for _, variant := range []string{"missing", "broken", "valid"} {
		t.Run(variant, func(t *testing.T) {
			term := Terminal{Storage: t.TempDir(), raw: true, themeName: "pair-dark"}
			dir := filepath.Join(term.Storage, "themes")
			if err := os.Mkdir(dir, 0700); err != nil {
				t.Fatal(err)
			}
			write := func(name, data string) {
				if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte(data), 0600); err != nil {
					t.Fatal(err)
				}
			}
			write("pair-dark", `{"type":"dark","colors":{"hint":"#00FF00"}}`)
			switch variant {
			case "broken":
				write("pair-light", "{")
			case "valid":
				write("pair-light", `{"type":"light","colors":{"hint":"#0000FF"}}`)
			}
			term.assistantStream = term.newReplyStream()
			for _, light := range []bool{true, false, true} {
				if !term.setBackgroundLocked(nil, &light) {
					t.Fatal("ignored background change")
				}
				if term.themePalette.Light != light {
					t.Errorf("wrong palette after switching to light=%v", light)
				}
				found := false
				for _, item := range term.themeOptions() {
					if item.name == "pair-dark" {
						found = true
						if strings.Contains(item.description, "· current") != (!light || variant == "valid") {
							t.Errorf("light=%v, got %s", light, item.description)
						}
					}
				}
				if !found || term.currentTheme() != "pair-dark" {
					t.Fatal("lost configured theme")
				}
			}
		})
	}
}

// Mirrors fx's live theme catalog test. Hold the first delivery until
// typing is complete so the test does not depend on disk speed.
func TestLiveThemeCatalogScansAndCoalesces(t *testing.T) {
	term := Terminal{Storage: t.TempDir(), themeName: "fx"}
	dir := filepath.Join(term.Storage, "themes")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	add := func(name string) {
		if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte(`{"type":"dark","colors":{"hint":"#123456"}}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	add("mine")
	l := &term.themes
	l.options = profile.BuiltinThemes()
	l.request(term.Storage)
	initial := <-l.result
	add("later")
	c := composer{themeOptions: term.themeOptions}
	c.set("  /the")
	l.observe(term.Storage, c.text)
	if l.rescan {
		t.Fatal("partial command triggered scan")
	}
	for _, char := range "me later" {
		c.edit(key(char))
		c.slash.update(&c)
		l.observe(term.Storage, c.text)
	}
	if !l.rescan || len(c.slash.items) != 0 || string(c.text) != "  /theme later" {
		t.Fatal("typing blocked or read the directory synchronously")
	}
	l.receive(term.Storage, initial)
	if l.result == nil || l.rescan {
		t.Fatal("missing queued scan")
	}
	l.observe(term.Storage, c.text)
	l.receive(term.Storage, <-l.result)
	if l.result != nil || !c.refreshThemeMenu(l.options, term.menuTheme()) || len(c.slash.items) != 1 || c.slash.items[0].name != "later" {
		t.Fatal("scan did not resolve latest query", c.slash.items)
	}
	l.observe(term.Storage, nil)
	l.observe(term.Storage, []rune("/theme-other"))
	if l.result != nil {
		t.Fatal("unrelated command triggered scan")
	}
	l.observe(term.Storage, []rune("/theme"))
	if l.result == nil {
		t.Fatal("reopening must refresh")
	}
	l.receive(term.Storage, <-l.result)
}

func TestThemeReservedFileCannotDisplaceBuiltin(t *testing.T) {
	term := Terminal{Storage: t.TempDir(), themeName: "off"}
	dir := filepath.Join(term.Storage, "themes")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "off.json"), []byte("{}"), 0600); err != nil {
		t.Fatal(err)
	}
	c := composer{themeOptions: term.themeOptions}
	c.set("/theme off")
	c.slash.update(&c)
	rows := c.slash.items
	if len(rows) != 2 || c.slash.selected != 0 || !strings.Contains(rows[0].description, "· current") || !strings.Contains(rows[1].description, "keeps for its own values") {
		t.Fatal(rows)
	}
}
