package profile

import (
	"context"
	"fmt"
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

func TestThemeFallbackNoticeForSibling(t *testing.T) {
	storage := t.TempDir()
	dir := filepath.Join(storage, "themes")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "demo-dark.json"), []byte(`{"type":"dark","syntax":{"keyword":"#abc"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	light := true
	if _, notice := StartupPalette(storage, "demo-dark", "settings.json", true, &light); notice != "" {
		t.Fatal(notice)
	}
	if err := os.WriteFile(filepath.Join(dir, "demo-light.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	p, notice := StartupPalette(storage, "demo-dark", "settings.json", true, &light)
	if !p.Light || !strings.Contains(notice, "demo-light.json is not valid JSON") {
		t.Fatal(notice)
	}
	if _, notice := StartupPalette(storage, "demo-dark", "settings.json", false, &light); notice != "" {
		t.Fatal(notice)
	}
}

func TestConfigThemeChecksDarkVariantBeforeSaving(t *testing.T) {
	storage := t.TempDir()
	if _, _, err := SetTheme(storage, "off"); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(storage, "settings.json")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(storage, "themes")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pair-light.json"), []byte(`{"type":"light","syntax":{"keyword":"#abc"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "pair-dark.json"), []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("COLORFGBG", "0;15")
	if _, _, err := SetTheme(storage, "pair-light"); err == nil || !strings.Contains(err.Error(), "pair-dark.json is not valid JSON") {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil || string(before) != string(after) {
		t.Fatalf("setting changed: %s %v", after, err)
	}
	light := true
	selection, err := SelectTheme(storage, "pair-light", &light)
	if err != nil || !selection.Palette.Light || selection.OtherMode {
		t.Fatal(selection, err)
	}
}

func TestThemeFilesCanUseBuiltinPaletteNames(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "themes")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "fx-dark.json")
	if err := os.WriteFile(path, []byte(`{"type":"dark","syntax":{"keyword":"#abc"}}`), 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("COLORTERM", "truecolor")
	dark := false
	selected, err := SelectTheme(root, "fx-dark", &dark)
	if err != nil {
		t.Fatal(err)
	}
	painter := selected.Palette.Painter("go")
	if !strings.Contains(painter.Line("var"), "38;2;170;187;204") || !NamedThemeFollowsBackground("fx-dark") || !strings.Contains(ThemeChoices(ThemeCatalog(root)), "fx-dark") {
		t.Fatal("expected the profile's fx-dark theme")
	}
}

func TestModThemeResolution(t *testing.T) {
	home := t.TempDir()
	t.Setenv("COLORFGBG", "15;0")
	t.Setenv("COLORTERM", "truecolor")
	write := func(file, data string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	palette := func(mode, color string) string {
		return fmt.Sprintf(`{"type":%q,"syntax":{"keyword":%q}}`, mode, color)
	}
	install := func(name string, files map[string]string) {
		t.Helper()
		src := t.TempDir()
		write(filepath.Join(src, "mod.json"), fmt.Sprintf(`{"name":%q,"version":"1"}`, name))
		for key, value := range files {
			write(filepath.Join(src, "themes", key+".json"), value)
		}
		if _, err := InstallMod(context.Background(), home, src, func(ModShow) error { return nil }); err != nil {
			t.Fatal(err)
		}
	}
	check := func(name, want string, light bool) {
		t.Helper()
		p := NamedPalette(home, name, true, &light)
		code := p.Painter("go")
		if got := code.Line("var x"); !strings.Contains(got, want+"mvar") {
			t.Fatalf("%s: %q, expected %s", name, got, want)
		}
	}
	write(filepath.Join(home, "settings.json"), `{"experimental":{"mods":true}}`)
	install("alpha", map[string]string{"clash": palette("dark", "#123"), "geist": palette("dark", "#123"), "demo-dark": palette("dark", "#abc"), "demo-light": palette("light", "#def")})
	write(filepath.Join(home, "themes", "zzz.json"), palette("dark", "#456"))
	var scanner ThemeScanner
	options := scanner.Scan(context.Background(), home)
	var order []string
	for _, option := range options {
		switch option.Name {
		case "geist":
			if option.Description != "mod alpha, dark" {
				t.Fatal(option)
			}
			order = append(order, option.Name)
		case "breadbin", "zzz", "clash", "demo-dark", "demo-light":
			order = append(order, option.Name)
		}
	}
	if got := strings.Join(order, ","); got != "geist,breadbin,zzz,clash,demo-dark,demo-light" {
		t.Fatal(got)
	}
	check("geist", "38;2;17;34;51", false)
	check("demo-dark", "38;2;221;238;255", true)
	install("beta", map[string]string{"clash": palette("dark", "#456"), "geist": palette("dark", "#456")})
	check("clash", "38;5;252", false)
	check("geist", "38;2;191;122;240", false)
	if _, _, err := SetTheme(home, "clash"); err == nil || !strings.Contains(err.Error(), "alpha, beta") {
		t.Fatal(err)
	}
	if _, _, err := SetTheme(home, "geist"); err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(home, "themes", "clash.json"), palette("dark", "#789"))
	check("clash", "38;2;119;136;153", false)
	for _, item := range ThemeCatalog(home) {
		if item.Name == "clash" && item.Diagnostic != "" {
			t.Fatal(item)
		}
	}
	if err := SetModEnabled(home, "beta", false); err != nil {
		t.Fatal(err)
	}
	check("geist", "38;2;17;34;51", false)
	path := filepath.Join(home, "mods", "alpha", "themes", "demo-light.json")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(home, "outside.json")
	write(outside, palette("light", "#f00"))
	if err := os.Symlink(outside, path); err != nil {
		t.Fatal(err)
	}
	for _, option := range scanner.Scan(context.Background(), home) {
		if option.Name == "demo-light" && !option.Invalid {
			t.Fatal("cached a mod theme replaced by a symlink")
		}
	}
	check("demo-dark", "38;5;238", true)
	if _, _, err := SetTheme(home, "demo-light"); err == nil {
		t.Fatal("accepted linked mod theme")
	}
}

func TestWorkspaceThemeAtLaunch(t *testing.T) {
	t.Setenv("GX_THEME", "")
	root := t.TempDir()
	repo, err := currentWorkspace()
	if err != nil {
		t.Fatal(err)
	}
	data := fmt.Sprintf(`{"theme":"geist","workspaces":{%q:{"theme":"dark"}}}`, repo)
	if err := os.WriteFile(filepath.Join(root, SettingsFile), []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	if got := ConfiguredTheme(root); got != "dark" {
		t.Fatal(got)
	}
	if name, _, err := SetTheme(root, "geist"); name != "geist" || err != nil {
		t.Fatal(name, err)
	}
	if got := ConfiguredTheme(root); got != "geist" {
		t.Fatal(got)
	}
}

// Ported from fx/src/core/themes/catalog.zig.
func TestThemeCatalogInvalidNamesAndOrder(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "themes")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"cursor-dark", "Cursor-light", "beige", "half", "off", "my theme"} {
		data := `{"type":"dark"}`
		if name == "half" {
			data = "{"
		}
		if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var names []string
	for _, row := range ThemeCatalog(root) {
		if row.Name == "light" || row.Name == "dark" {
			continue
		}
		name := row.Name
		if row.Invalid {
			name += "!"
			if row.Diagnostic == "" {
				t.Error("missing diagnostic", name)
			}
		}
		names = append(names, name)
	}
	if got := strings.Join(names, ","); got != "off,fx,geist,breadbin,dotmatrix,beige,cursor-dark,Cursor-light,half!,my theme!,off!" {
		t.Fatal(got)
	}
}

func TestThemeScannerReusesOnlyUnchangedFiles(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "themes")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	write := func(name, data string) string {
		path := filepath.Join(dir, name+".json")
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	a := write("a", `{"type":"dark"}`)
	b := write("b", `{"type":"dark"}`)
	var scanner ThemeScanner
	scan := func() { scanner.Scan(context.Background(), root) }
	scan()
	old := scanner.previous[a]
	scan()
	if len(scanner.previous) != 2 || scanner.previous[a].info != old.info {
		t.Fatal("reinspected unchanged file")
	}
	write("a", "{")
	c := write("c", `{"type":"light"}`)
	if err := os.Remove(b); err != nil {
		t.Fatal(err)
	}
	scan()
	if len(scanner.previous) != 2 || !scanner.previous[a].option.Invalid || scanner.previous[c].option.Description != "your file, light" {
		t.Fatal(scanner.previous)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if scanner.Scan(ctx, root) != nil || len(scanner.previous) != 2 {
		t.Fatal("cancelled scan replaced previous snapshot")
	}
	write("a", `{"type":"dark"}`)
	scan()
	if scanner.previous[a].option.Invalid {
		t.Fatal("repair ignored")
	}
}

func TestThemeCatalogEscapesUnsafeName(t *testing.T) {
	item := (themeSource{}).option("\x1b]0;x")
	if !item.Invalid || item.Name != `\x1b]0;x` || strings.Contains(item.Diagnostic, "\x1b") {
		t.Fatal(item)
	}
}
