package terminal

import (
	"strings"
	"testing"
)

func TestSlashSelectionScrollAndDismiss(t *testing.T) {
	var c composer
	c.set("/")
	c.slash.update(&c)
	for step, want := range []int{0, 1, 2, 3, 4, 4} {
		rows := c.slash.rows(80, 29)
		if !strings.HasPrefix(rows[1+want], "❯ ") {
			t.Fatalf("selected row %d: %v", want, rows)
		}
		if step < 5 {
			c.slashKey(down)
		}
	}
	c.slashKey(up)
	if rows := c.slash.rows(80, 29); !strings.HasPrefix(rows[4], "❯ ") {
		t.Fatal(rows)
	}
	c.slashKey(27)
	c.edit('m')
	c.slash.update(&c)
	if len(c.slash.items) != 0 {
		t.Fatal("typing after Escape reopened the menu")
	}
	c.edit(21)
	c.slash.update(&c)
	c.edit('/')
	c.slash.update(&c)
	if len(c.slash.items) == 0 {
		t.Fatal("new slash trigger failed to reopen the menu")
	}
}

func TestSlashFuzzyTab(t *testing.T) {
	var c composer
	c.set("   /name")
	c.slash.update(&c)
	if !c.slashKey('\t') || string(c.text) != "/rename" {
		t.Fatal(string(c.text))
	}
	c.slashKey(27)
	if !c.slashKey('\t') || string(c.text) != "/rename" {
		t.Fatal("Tab edited dismissed slash query")
	}
}
