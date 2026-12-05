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
