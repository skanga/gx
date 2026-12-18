package terminal

import (
	"strings"
	"testing"

	"gx/internal/syntax"
)

func TestSlashPickerStyles(t *testing.T) {
	palette, ok := syntax.ParsePalette([]byte(`{"colors":{"approval_button_inactive":{"bg":"#123456"},"selected_completion":"#abcdef","dim":"#112233"}}`), true)
	if !ok {
		t.Fatal("theme")
	}
	m := slashMenu{items: []slashCommand{{name: "first"}, {name: "other"}}}
	for _, cmd := range []string{"", "/theme", "/login", "/mcp", "/model", "/provider", "/effort", "/copy"} {
		m.command = cmd
		want := "\x1b[38;2;171;205;239m"
		rows := m.rows(16, 8, palette, true)
		if !strings.HasPrefix(rows[1], want+"❯ first") || !strings.HasPrefix(rows[2], "\x1b[38;2;17;34;51m  other") {
			t.Fatalf("%q: %q", cmd, rows)
		}
		if blockWidth(rows[1]) > 16 || blockWidth(rows[2]) > 16 {
			t.Fatalf("overflow %q", rows)
		}
	}
}

func TestPickerThemes(t *testing.T) {
	editor, ok := syntax.ParsePalette([]byte(`{"colors":{"editor.foreground":"#abcdef","editor.background":"#000000","editor.lineHighlightBackground":"#ffffff80"}}`), true)
	if !ok {
		t.Fatal("editor theme")
	}
	for _, tc := range []struct {
		palette syntax.Palette
		want    string
	}{
		{editor, "\x1b[38;2;171;205;239;48;2;128;128;128mitem\x1b[39m\x1b[49m"},
		{syntax.Builtin(false), "\x1b[48;5;239m\x1b[38;5;255mitem\x1b[39m\x1b[49m"},
		{syntax.Builtin(true), "\x1b[48;5;251m\x1b[38;5;237mitem\x1b[39m\x1b[49m"},
		{syntax.Off(), "\x1b[7mitem\x1b[27m"},
		{syntax.Palette{}, "item"},
	} {
		if got := tc.palette.Paint(pickerFill, "item"); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
}

func TestStagePickerWindowAndFiltering(t *testing.T) {
	palette := syntax.Builtin(false)
	p := sessionPicker{label: "Provider", selected: 3, all: []pickerItem{
		{text: "vercel", search: "gateway vercel"}, {text: "codex", search: "codex"}, {text: "grok", search: "grok"}, {text: "chat", search: "chat"},
	}}
	p.items = p.all
	rows := p.stageRows(20, 2, palette)
	if len(rows) != 2 || rows[0] != palette.Paint("dim", "  3  grok") || rows[1] != palette.Paint("selected_completion", "  4  chat") {
		t.Fatalf("last page %q", rows)
	}
	p.filter("co")
	rows = p.stageRows(20, 3, palette)
	if len(rows) != 1 || rows[0] != palette.Paint("selected_completion", "  1  codex") {
		t.Fatalf("filtered %q", rows)
	}
	p.label = "Google credential"
	if got := p.stageRows(20, 3, palette)[0]; got != palette.Paint("selected_completion", "  1  codex") {
		t.Fatal(got)
	}
	if got := p.stageRows(20, 3, syntax.Palette{})[0]; got != "❯ 1  codex" {
		t.Fatal(got)
	}
	p.filter("absent")
	if got := p.stageRows(4, 1, syntax.Palette{}); len(got) != 1 || got[0] != "No m" {
		t.Fatal(got)
	}
}

func TestEffortQueryAndShortViewport(t *testing.T) {
	p := &sessionPicker{label: "Effort", modelCurrent: "acme/thinker"}
	for _, level := range []string{"default", "low", "medium", "high", "xhigh"} {
		p.all = append(p.all, pickerItem{search: level, text: level})
	}
	p.filter("")
	key := func(k key) {
		t.Helper()
		if choose, err := p.input(inputEvent{key: k}); choose || err != nil {
			t.Fatalf("key %d: choose %v, error %v", k, choose, err)
		}
	}
	for i, it := range p.all {
		if i > 0 {
			key(down)
		}
		rows := p.stageRows(59, 11, syntax.Palette{})
		if len(rows) != 2 || rows[0] != "Effort 5  acme/thinker" || rows[1] != "❯ "+it.text {
			t.Fatalf("step %d: %q", i, rows)
		}
	}
	key('h')
	key('\t')
	if len(p.items) != 2 || p.query != "h" || p.selected != 0 {
		t.Fatalf("filter %q: %v", p.query, p.items)
	}
	key(21)
	if p.query != "" || len(p.items) != 5 {
		t.Fatalf("clear %q: %v", p.query, p.items)
	}
	key('h')
	key('g')
	key(left)
	key('i')
	if p.query != "hig" || len(p.items) != 2 {
		t.Fatalf("insert %q: %v", p.query, p.items)
	}
}
