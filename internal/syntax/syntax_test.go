package syntax

import (
	"regexp"
	"strings"
	"testing"
)

func TestSyntaxColors(t *testing.T) {
	ansi := regexp.MustCompile(`\x1b\[[0-9;]*m`)
	for _, tc := range []struct{ language, source, token string }{
		{"ZIG", `const value = "const"; // return`, "const"},
		{"tsx", "const ready = true;", "const"},
		{"py", "def ready(): return True", "def"},
		{"SQL", "SELECT id FROM users", "SELECT"},
		{"docker", "FROM alpine:3.20", "FROM"},
		{"cpp", "class Ready { public: bool value = true; };", "class"},
		{"csharp", "public class Ready {}", "public"},
		{"gql", "query { actor }", "query"},
		{"patch", "@@ -1 +1 @@", "@@ -1 +1 @@"},
		{"sh", `echo "$HOME" | tail -2`, "$HOME"},
		{"pwsh", "Function Ready {}", "Function"},
	} {
		p := New(tc.language, false)
		got := p.Line(tc.source)
		if !strings.Contains(got, p.keyword+tc.token+reset) || ansi.ReplaceAllString(got, "") != tc.source {
			t.Errorf("%s: %q", tc.language, got)
		}
	}
	p := New("js", true)
	if got := p.Line("/* comment"); got != p.comment+"/* comment"+reset {
		t.Fatal(got)
	}
	want := p.comment + "extends */" + reset + " " + p.keyword + "const" + reset + " x = " + p.literal + "\"ready\"" + reset
	if got := p.Line("extends */ const x = \"ready\""); got != want {
		t.Fatal(got)
	}
	for _, tag := range []string{"unknown", "Text"} {
		p := New(tag, false)
		if got := p.Line("123 # visible"); got != "123 # visible" {
			t.Fatal(tag, got)
		}
	}
}
func TestInferFence(t *testing.T) {
	for input, want := range map[string]string{
		"const hook = {} as Hook":      "ts",
		"{\"a\": true}":                "json",
		"#! /usr/bin/env bash":         "sh",
		"class Hello:":                 "python",
		"SELECT id\nFROM orders":       "sql",
		"from alpine":                  "dockerfile",
		"package main\nfunc main() {}": "go",
		"pub fn id() -> usize { 1 }":   "rust",
		"--- old\n+++ new":             "diff",
		"42":                           "", "{broken": "", "SELECT a FROMAGE": "", "const x = 1;": "",
	} {
		if got := Infer(input); got != want {
			t.Errorf("%q: got %q want %q", input, got, want)
		}
	}
}

func TestNativeSyntaxRoles(t *testing.T) {
	palette, ok := ParsePalette([]byte(`{"syntax":{"type":{"fg":"#abc","bg":"#000","bold":true,"italic":true},"function":"#123","number":"#456","punctuation":"#789","constant":"#fed","operator":"#ffe","variable":"#eef"}}`), true)
	if !ok {
		t.Fatal("theme rejected")
	}
	p := palette.Painter("ts")
	got := p.Line("const x: Config = load(true, 12);")
	for _, want := range []string{"\x1b[1;3;38;2;170;187;204;48;2;0;0;0mConfig\x1b[39m\x1b[49m\x1b[22m\x1b[23m", "\x1b[38;2;17;34;51mload", "\x1b[38;2;255;238;221mtrue", "\x1b[38;2;68;85;102m12", "\x1b[38;2;119;136;153m:"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
	sh := palette.Painter("sh")
	got = sh.Line("if echo true | head $HOME")
	for _, want := range []string{palette.keyword + "if" + reset, palette.function + "echo" + reset + " true ", palette.operator + "|" + reset, palette.variable + "$HOME" + reset} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
}

func TestNativePaletteValidation(t *testing.T) {
	for _, bad := range []string{`{"syntax":{"keyword":"\u001b[31m"}}`, `{"syntax":{"string":"#ffffff80"}}`, `{"syntax":{"type":{"bold":true}}}`, `{"syntax":{"comment":{"fg":"#fff","italic":1}}}`, `{"colors":{"diff_added_marker":{"bg":"#fff"}}}`} {
		if _, ok := ParsePalette([]byte(bad), true); ok {
			t.Errorf("accepted %s", bad)
		}
	}
	palette, ok := ParsePalette([]byte(`{"type":"LIGHT","syntax":false}`), false)
	if !ok || !palette.Light {
		t.Fatal("disabled light theme rejected")
	}
	p := palette.Painter("diff")
	if got := p.Line("+new"); got != "+new" {
		t.Fatal(got)
	}
}

func TestEditorThemeScopePrecedence(t *testing.T) {
	const theme = `{"colors":{"editor.background":"#eee","editorGutter.addedBackground":"#00000080","terminal.ansiRed":"#f00"},
	"tokenColors":[
		{"scope":"keyword","settings":{"foreground":"#111"}},
		{"scope":"keyword.control","settings":{"foreground":"#222"}},
		{"scope":["string, keyword"],"settings":{"foreground":"#333","fontStyle":"italic"}},
		{"scope":"keyword source.go","settings":{"foreground":"#444"}},
		{"scope":"constant.numeric","settings":{"foreground":"#555"}},
		{"scope":"entity.name.function","settings":{"foreground":"#666"}},
		{"scope":"keyword","settings":{"foreground":"malformed"}}
	]}`
	p, ok := ParsePalette([]byte(theme), true)
	if !ok || !p.Light {
		t.Fatal("expected inferred light theme")
	}
	code := p.Painter("ts")
	got := code.Line("const s = load(true, 12);")
	for _, want := range []string{"\x1b[3;38;2;51;51;51mconst\x1b[39m\x1b[23m", "\x1b[38;2;102;102;102mload", "\x1b[38;2;85;85;85mtrue", "\x1b[38;2;85;85;85m12"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
	diff := p.Painter("diff")
	if got := diff.Line("+added"); got != "\x1b[38;2;119;119;119m+added\x1b[39m" {
		t.Fatal(got)
	}
	if got := diff.Line("-removed"); got != "\x1b[38;2;255;0;0m-removed\x1b[39m" {
		t.Fatal(got)
	}
	for _, input := range []string{`{"type":"hc-light","tokenColors":[]}`, `{"colors":{"editor.background":"#fff"}}`} {
		if p, ok := ParsePalette([]byte(input), false); !ok || !p.Light {
			t.Error(input)
		}
	}
	if _, ok := ParsePalette([]byte(`{"type":"unknown","tokenColors":[]}`), true); ok {
		t.Fatal("invalid type accepted")
	}
}

func TestAgentStyleUsesOnlyConfiguredColors(t *testing.T) {
	p, ok := ParsePalette([]byte(`{"colors":{"agent_2":"#123456","agent_5":{"fg":"#fedcba","bold":true}}}`), true)
	if !ok {
		t.Fatal("palette")
	}
	for _, tc := range []struct{ name, slot string }{{"main", "agent_2"}, {"scout", "agent_5"}, {"tester", "agent_2"}, {"", ""}} {
		want, end := p.Style(tc.slot, "", "")
		got, close := p.AgentStyle(tc.name)
		if got != want || close != end || tc.name != "" && got == "" {
			t.Fatalf("%q: %q %q, want %q %q", tc.name, got, close, want, end)
		}
	}
	if open, close := Builtin(false).AgentStyle("scout"); open != "" || close != "" {
		t.Fatalf("unexpected style %q %q", open, close)
	}
}
