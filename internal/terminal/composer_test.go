package terminal

import (
	"strings"
	"testing"
)

// Mirrors the cursor and history cases in fx/tests/e2e/tui-keybindings.test.ts.
func TestHistoryRestoresUnsubmittedDraft(t *testing.T) {
	var c composer
	c.remember("first")
	c.remember("二番目")
	c.set("draft")
	for _, k := range []key{up, up, down} {
		c.edit(k)
	}
	if string(c.text) != "二番目" {
		t.Fatal(string(c.text))
	}
	c.edit(left)
	c.edit(127)
	if string(c.text) != "二目" {
		t.Fatal(string(c.text))
	}
	c.edit(down)
	if string(c.text) != "draft" {
		t.Fatal(string(c.text))
	}
	c.edit(home)
	c.edit(del)
	c.edit(end)
	c.edit('!')
	c.edit(left)
	c.edit(21)
	if string(c.text) != "!" || c.cursor != 0 {
		t.Fatal(string(c.text), c.cursor)
	}
}

func TestViewportAndControls(t *testing.T) {
	var c composer
	c.set("012345世界")
	c.edit(left)
	text, back := c.viewport(4)
	if text != "世界" || back != 2 {
		t.Fatal(text, back)
	}
	c.edit(home)
	text, back = c.viewport(4)
	if text != "0123" || back != 4 {
		t.Fatal(text, back)
	}
	if s := clean("+\treturn 5\n\x1b[2J"); s != "+\treturn 5\n�[2J" {
		t.Fatal(s)
	}
}

func TestBracketedPasteNeverSubmitsEmbeddedNewlines(t *testing.T) {
	queue := make(chan inputEvent, 80)
	readInput(strings.NewReader("\x1b[200~one\ntwo\x03\x1b[201~\x1b[D\r"), true, queue, nil)
	var c composer
	for {
		ev := <-queue
		if ev.eof {
			t.Fatal("missing enter")
		}
		if ev.key == '\r' {
			break
		}
		if ev.key == '\n' || ev.key == 3 {
			t.Fatal("unescaped paste control")
		}
		c.edit(ev.key)
	}
	if string(c.text) != "one two" || c.cursor != 6 {
		t.Fatal(c)
	}
}
