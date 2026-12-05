package terminal

import (
	"strings"
	"testing"

	"gx/internal/workspace"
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

func TestInlineSkillDraft(t *testing.T) {
	var c composer
	for _, text := range []string{`read @"two words/$file`, `read @two\ words/$file`, `/skills $name`, `ignore \$name`} {
		c.set(text)
		if c.inlineStart() != -1 {
			t.Errorf("opened completion in %q", text)
		}
	}
	c.set("α $rev")
	start := c.inlineStart()
	if start != 2 {
		t.Fatalf("completion start %d", start)
	}
	c.inline = &inlineSkills{start: start, matches: []workspace.Skill{{Name: "review", Path: "first"}, {Name: "review", Path: "second"}}}
	c.inlineKey(down)
	c.inlineKey('\t')
	c.edit(home)
	c.edit('β')
	if skills := c.selectedSkills(); len(skills) != 1 || skills[0].Path != "second" || c.bound[0].start != 3 {
		t.Fatal(c.bound)
	}
	c.cursor = 5
	if c.inlineStart() != -1 {
		t.Fatal("completion in middle of draft")
	}
	c.edit(del)
	if len(c.selectedSkills()) != 0 {
		t.Fatal("edited token kept its binding")
	}
}

func TestInlineSkillSuffix(t *testing.T) {
	for _, accept := range []key{right, '\t'} {
		for _, tc := range []struct{ query, suffix string }{
			{"MAN", "界-review"}, {"", ""}, {"man界-review", ""}, {"metadata", ""},
		} {
			var c composer
			c.set("see $" + tc.query)
			c.inline = &inlineSkills{start: 4, catalog: []workspace.Skill{{Name: "man界-review", Path: "selected", Description: "metadata"}}}
			c.updateInline(nil)
			if got := c.inline.visibleSuffix(1); got != "" || c.inlineKey(right) {
				t.Fatal(tc, got)
			}
			if got := c.inline.visibleSuffix(80); got != tc.suffix {
				t.Fatal(tc, got)
			}
			if tc.suffix == "" {
				continue
			}
			if got := c.inline.visibleSuffix(2); got != "界" {
				t.Fatal(got)
			}
			if !c.inlineKey(accept) || len(c.selectedSkills()) != 1 || c.selectedSkills()[0].Path != "selected" {
				t.Fatal(c.bound)
			}
			c.edit(' ')
			if string(c.text) != "see $man界-review " {
				t.Fatal(string(c.text))
			}
			c.edit(' ')
			if string(c.text) != "see $man界-review  " {
				t.Fatal(string(c.text))
			}
		}
	}
}
