package rex

import (
	"strings"
	"testing"
)

func TestManagedLine(t *testing.T) {
	for _, text := range []string{"", "-- user", "-- user\n", "-- user\r", "a\r\nb", "a\r\nb\r\n"} {
		next := addLine(text)
		if addLine(next) != next || removeLine(next) != text {
			t.Errorf("%q: add/remove produced %q", text, removeLine(next))
		}
	}
	for _, require := range []string{`require("gx")`, `require('gx')`, `require "gx"`, `require 'gx'`, `require"gx"`, `require'gx'`} {
		if !foreignRequire("  " + require + " -- keep") {
			t.Fatal(require)
		}
	}
	if got := removeLine("a\r\n" + requireLine + "\r\nb"); got != "a\r\nb" {
		t.Fatal(got)
	}
}

func TestRuleModule(t *testing.T) {
	const path = "/session files/café"
	got := ruleModule("/usr/local/bin/gx", path)
	if strings.Count(got, `"--resume", rex.match.under("/session\032files/caf\195\169")`) != 2 || !strings.Contains(got, `rex.set("resume.trust.gx_path", { command = { "/usr/local/bin/gx"`) {
		t.Fatal(got)
	}
	if strings.Contains(ruleModule("/proc/self/exe", path), "gx_path") {
		t.Fatal("transient executable in module")
	}
}
