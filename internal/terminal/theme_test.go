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
