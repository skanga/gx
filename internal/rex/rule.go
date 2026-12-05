// Package rex integrates saved gx sessions with the Rex terminal.
package rex

import (
	"fmt"
	"strings"
)

const requireLine = `require("gx") -- gx resume rule; turn it off with the rex_resume_rule setting`
const moduleHeader = "-- Written by gx. gx owns this file and its Rex resume rule."

func quotedLua(s string) string {
	var b strings.Builder
	b.WriteByte('"')
	for i := range len(s) {
		c := s[i]
		switch {
		case c >= 'A' && c <= 'Z', c >= 'a' && c <= 'z', c >= '0' && c <= '9', strings.IndexByte("/._-", c) >= 0:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "\\%03d", c)
		}
	}
	b.WriteByte('"')
	return b.String()
}

func ruleModule(executable, sessions string) string {
	var b strings.Builder
	b.WriteString(moduleHeader + "\n-- Turn it off with the rex_resume_rule setting in gx's settings.json.\n")
	rule := func(key, command string) {
		fmt.Fprintf(&b, "rex.set(%s, { command = { %s, \"--resume\", rex.match.under(%s) } })\n", quotedLua(key), quotedLua(command), quotedLua(sessions))
	}
	rule("resume.trust.gx", "gx")
	if executable != "" && executable != "gx" && !strings.HasPrefix(executable, "/proc/") {
		rule("resume.trust.gx_path", executable)
	}
	return b.String()
}

func ownedLine(text string) (start, end int) {
	for start = 0; start < len(text); {
		line, _, lf := strings.Cut(text[start:], "\n")
		end = start + len(line)
		if strings.TrimSuffix(line, "\r") == requireLine {
			return start, end
		}
		if !lf {
			break
		}
		start = end + 1
	}
	return -1, -1
}

func foreignRequire(text string) bool {
	for _, line := range strings.Split(text, "\n") {
		for _, prefix := range []string{`require("gx")`, `require('gx')`, `require "gx"`, `require 'gx'`, `require"gx"`, `require'gx'`} {
			if strings.HasPrefix(strings.TrimLeft(line, " \t"), prefix) {
				return true
			}
		}
	}
	return false
}

func newline(text string) string {
	before, _, found := strings.Cut(text, "\n")
	if found && strings.HasSuffix(before, "\r") {
		return "\r\n"
	}
	return "\n"
}

func addLine(text string) string {
	if start, _ := ownedLine(text); start >= 0 {
		return text
	}
	if text == "" || strings.HasSuffix(text, "\n") {
		return text + requireLine + newline(text)
	}
	return text + newline(text) + requireLine
}
func removeLine(text string) string {
	start, end := ownedLine(text)
	if start < 0 {
		return text
	}
	if end < len(text) {
		return text[:start] + text[end+1:]
	}
	if start == 0 {
		return ""
	}
	start--
	if start > 0 && text[start-1] == '\r' && newline(text[:start-1]) == "\r\n" {
		start--
	}
	return text[:start]
}
