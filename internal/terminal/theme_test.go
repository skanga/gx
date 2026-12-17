package terminal

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
		c.slash.update(&c)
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
	check("azure", "amber", false)
	write("amber", valid)
	c.set("/theme a")
	check("amber", "azure", true)
}
