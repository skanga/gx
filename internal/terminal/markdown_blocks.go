package terminal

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

func (m *MarkdownStream) listShift(line string) int {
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

func (m *MarkdownStream) themed(text, slot, open, close string) string {
	open, close = m.palette.MarkdownStyle(slot, open, close)
	return m.styled(text, open, close)
}

func (m *MarkdownStream) styled(text, open, close string) string {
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

func (m *MarkdownStream) blockLine(line string) {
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
	var markerText strings.Builder
	continuation := strings.Repeat(" ", shift)
	if prefix != "" {
		continuation = m.themed(prefix, "quote", "\x1b[2m", "\x1b[22m")
	}
	markerText.WriteString(continuation)
	switch {
	case heading != nil:
		styles := [...]string{"", "\x1b[1;4m", "\x1b[1m", "\x1b[4m", "\x1b[1;2m", "\x1b[2;4m", "\x1b[2m"}
		open, close := m.palette.MarkdownStyle("heading", styles[len(heading[1])], "\x1b[0m")
		content := m.inlineMarkdown(closingHashes.ReplaceAllString(heading[2], ""))
		if m.color {
			content = strings.ReplaceAll(content, "\x1b[0m", "\x1b[0m"+open)
		}
		m.writeBlock(markerText.String(), continuation, m.styled(content, open, close))
	case prefix == "" && thematicRule(body):
		fmt.Fprint(m.out, m.themed(strings.Repeat("─", min(m.columns(), 48)), "rule", "", ""))
	case list != nil:
		indent, marker, content := list[1], list[2], list[3]
		fmt.Fprint(&markerText, indent)
		ordered := marker[0] >= '0' && marker[0] <= '9'
		if ordered {
			if prefix == "" {
				pad := max(0, 4-len(marker))
				fmt.Fprint(&markerText, strings.Repeat(" ", pad))
				m.ordered = append(m.ordered, orderedIndent{len(indent) + len(marker) + 1, shift + pad})
			}
			fmt.Fprint(&markerText, m.themed(marker, "list_marker", "\x1b[2m", "\x1b[22m"), " ")
		}
		if len(content) >= 3 && (len(content) == 3 || content[3] == ' ') && (content[:3] == "[ ]" || content[:3] == "[x]" || content[:3] == "[X]") {
			if content[1] == ' ' {
				fmt.Fprint(&markerText, m.styled("☐", "\x1b[2m", "\x1b[22m"))
			} else {
				color := "\x1b[38;5;252m"
				if m.palette.Light {
					color = "\x1b[38;5;238m"
				}
				fmt.Fprint(&markerText, m.themed("✓", "task_completed", color, "\x1b[39m"))
			}
			content = content[3:]
			if strings.HasPrefix(content, " ") {
				markerText.WriteByte(' ')
				content = content[1:]
			}
		} else if !ordered {
			fmt.Fprint(&markerText, m.themed("• ", "list_marker", "\x1b[2m", "\x1b[22m"))
		}
		if prefix == "" {
			continuation = strings.Repeat(" ", blockWidth(markerText.String()))
		}
		m.writeBlock(markerText.String(), continuation, m.inlineMarkdown(content))
	default:
		if shift > 0 && prefix == "" {
			trim := strings.TrimLeft(body, " \t")
			markerText.WriteString(body[:len(body)-len(trim)])
			continuation = strings.Repeat(" ", blockWidth(markerText.String()))
			body = trim
		}
		m.writeBlock(markerText.String(), continuation, m.inlineMarkdown(body))
	}
}
