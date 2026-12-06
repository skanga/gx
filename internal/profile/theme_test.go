package profile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestShippedSyntaxVariants(t *testing.T) {
	t.Setenv("COLORTERM", "")
	t.Setenv("TERM_PROGRAM", "")
	dir := t.TempDir()
	for _, tc := range []struct{ name, dark, light string }{
		{"geist", "191;122;240", "120;32;188"},
		{"beige", "252;166;122", "156;74;26"},
		{"breadbin", "185;184;254", "83;73;159"},
		{"dotmatrix", "169;203;45", "78;97;0"},
	} {
		t.Setenv("GX_THEME", tc.name)
		for _, variant := range []struct {
			hint, color string
			light       bool
		}{{"15;0", tc.dark, false}, {"1;3;15", tc.light, true}} {
			t.Setenv("COLORFGBG", variant.hint)
			p := SyntaxPalette(dir, true, nil)
			code := p.Painter("go")
			if got := code.Line("var x"); p.Light != variant.light || !strings.Contains(got, "38;2;"+variant.color+"mvar") {
				t.Errorf("%s %s: %q", tc.name, variant.hint, got)
			}
		}
	}
}

func TestProfileThemeOverridesAndSibling(t *testing.T) {
	t.Setenv("COLORTERM", "truecolor")
	t.Setenv("COLORFGBG", "0;15")
	dir := t.TempDir()
	themes := filepath.Join(dir, "themes")
	if err := os.Mkdir(themes, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, src string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(themes, name+".json"), []byte(src), 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(name, color string) {
		t.Helper()
		t.Setenv("GX_THEME", name)
		p := SyntaxPalette(dir, true, nil)
		code := p.Painter("go")
		if got := code.Line("var"); !strings.Contains(got, color+"mvar") {
			t.Errorf("%s gave %q", name, got)
		}
	}
	write("Example_Dark", `{"type":"dark","syntax":{"keyword":"#000"}}`)
	check("Example_Dark", "38;5;238")
	write("Example_Light", `{"type":"light","syntax":{"keyword":"#abc"}}`)
	check("Example_Dark", "38;2;170;187;204")
	write("geist", `{"type":"light","syntax":{"keyword":"#123"}}`)
	check("geist", "38;2;17;34;51")
	write("geist", "{")
	check("geist", "38;5;238")
	check("dark", "38;5;252")
}
