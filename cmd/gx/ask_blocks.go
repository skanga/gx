package main

import (
	"fmt"
	"regexp"
	"strings"
)

var listLine = regexp.MustCompile(`^([ \t]*)([-*+•]|[0-9]{1,9}[.)])[ \t](.*)$`)
var possibleOrdered = regexp.MustCompile(`^[0-9]{1,9}([.)]([ \t].*)?)?$`)
var headingLine = regexp.MustCompile(`^ {0,3}(#{1,6}) (.*)$`)
var closingHashes = regexp.MustCompile(`(^|[ \t]+)#+[ \t]*$`)

type orderedIndent struct{ column, shift int }

func (m *markdownStream) listShift(line string) int {
	if strings.TrimSpace(line) == "" {
		return 0
	}
	indent := len(line) - len(strings.TrimLeft(line, " \t"))
	for len(m.ordered) > 0 {
		parent := m.ordered[len(m.ordered)-1]
		if indent >= parent.column {
			return parent.shift
		}
		m.ordered = m.ordered[:len(m.ordered)-1]
	}
	return 0
}

func thematicRule(line string) bool {
	s := strings.TrimSpace(line)
	if len(s) < 3 || !strings.ContainsRune("-*_", rune(s[0])) {
		return false
	}
	count := 0
	for i := range len(s) {
		switch s[i] {
		case s[0]:
			count++
		case ' ', '\t':
		default:
			return false
		}
	}
	return count >= 3
}

func quotePrefix(line string) (prefix, body string) {
	body = strings.TrimLeft(line, " ")
	indent := line[:len(line)-len(body)]
	depth := 0
	for body == ">" || strings.HasPrefix(body, "> ") {
		depth++
		body = strings.TrimPrefix(body[1:], " ")
	}
	if depth == 0 {
		return "", line
	}
	return indent + strings.Repeat("│ ", depth), body
}

func (m *markdownStream) styled(text, open, close string) string {
	if m.color {
		return open + text + close
	}
	return text
}

func containsTablePipe(s string) bool {
	escaped := false
	for _, c := range s {
		if c == '|' && !escaped {
			return true
		}
		escaped = c == '\\' && !escaped
	}
	return false
}

func (m *markdownStream) blockLine(line string) {
	shift := m.listShift(line)
	prefix, body := quotePrefix(line)
	heading := headingLine.FindStringSubmatch(body)
	list := listLine.FindStringSubmatch(body)
	paragraph := heading == nil && list == nil && strings.TrimSpace(body) != "" && !thematicRule(body) && !containsTablePipe(body) && fenceRun(strings.TrimSpace(body)) == ""
	switch {
	case prefix != "":
		m.quote = ""
		prefix = strings.Repeat(" ", shift) + prefix
		if paragraph {
			m.quote = prefix
		}
	case paragraph && m.quote != "":
		prefix = m.quote
	default:
		m.quote = ""
	}
	if prefix != "" {
		fmt.Fprint(m.out, m.styled(prefix, "\x1b[2m", "\x1b[22m"))
	} else {
		fmt.Fprint(m.out, strings.Repeat(" ", shift))
	}
	switch {
	case heading != nil:
		styles := [...]string{"", "\x1b[1;4m", "\x1b[1m", "\x1b[4m", "\x1b[1;2m", "\x1b[2;4m", "\x1b[2m"}
		open := styles[len(heading[1])]
		content := inlineMarkdown(closingHashes.ReplaceAllString(heading[2], ""), m.color)
		if m.color {
			content = strings.ReplaceAll(content, "\x1b[0m", "\x1b[0m"+open)
		}
		fmt.Fprint(m.out, m.styled(content, open, "\x1b[0m"))
	case prefix == "" && thematicRule(body):
		fmt.Fprint(m.out, strings.Repeat("─", min(m.columns(), 48)))
	case list != nil:
		indent, marker, content := list[1], list[2], list[3]
		fmt.Fprint(m.out, indent)
		ordered := marker[0] >= '0' && marker[0] <= '9'
		if ordered {
			if prefix == "" {
				pad := max(0, 4-len(marker))
				fmt.Fprint(m.out, strings.Repeat(" ", pad))
				m.ordered = append(m.ordered, orderedIndent{len(indent) + len(marker) + 1, shift + pad})
			}
			fmt.Fprint(m.out, m.styled(marker, "\x1b[2m", "\x1b[22m"), " ")
		}
		if len(content) >= 3 && (len(content) == 3 || content[3] == ' ') && (content[:3] == "[ ]" || content[:3] == "[x]" || content[:3] == "[X]") {
			if content[1] == ' ' {
				fmt.Fprint(m.out, m.styled("☐", "\x1b[2m", "\x1b[22m"))
			} else {
				color := "\x1b[38;5;252m"
				if m.light {
					color = "\x1b[38;5;238m"
				}
				fmt.Fprint(m.out, m.styled("✓", color, "\x1b[39m"))
			}
			content = content[3:]
		} else if !ordered {
			fmt.Fprint(m.out, m.styled("• ", "\x1b[2m", "\x1b[22m"))
		}
		fmt.Fprint(m.out, inlineMarkdown(content, m.color))
	default:
		fmt.Fprint(m.out, inlineMarkdown(body, m.color))
	}
}
