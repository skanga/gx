package terminal

import (
	"regexp"
	"strings"
)

func firstCodeLine(text string, shell bool) string {
	for text != "" {
		line, next, _ := strings.Cut(text, "\n")
		line = strings.TrimLeft(line, " \t\r")
		if line != "" && (!shell || line[0] != '#') {
			return line
		}
		text = next
	}
	return ""
}

func (s *copyScanner) addCode(language, code string) {
	shell := false
	switch strings.ToLower(language) {
	case "sh", "shell", "bash", "zsh", "fish":
		shell = true
	}
	first := firstCodeLine(code, shell)
	kind := "code"
	if shell || language == "" && strings.HasPrefix(first, "$ ") {
		kind = "cmd"
		if strings.HasPrefix(first, "$ ") {
			code = promptedCopyCommands(code)
			first = firstCodeLine(code, true)
		}
	}
	if first == "" {
		first = language
	}
	s.add(kind, first, code)
}

// Only lines belonging to prompted commands enter a transcript target. The
// lexer tracks open quotes and substitutions without evaluating the command.
func promptedCopyCommands(text string) string {
	var out strings.Builder
	var lexer copyShellLexer
	continuation := false
	for text != "" {
		raw, rest, lf := strings.Cut(text, "\n")
		text = rest
		line := raw
		ending := ""
		if lf {
			line = strings.TrimSuffix(raw, "\r")
			ending = raw[len(line):] + "\n"
		}
		if !continuation {
			var ok bool
			line, ok = strings.CutPrefix(strings.TrimLeft(line, " \t\r"), "$ ")
			if !ok {
				continue
			}
			lexer = copyShellLexer{wordStart: true}
		}
		out.WriteString(line)
		out.WriteString(ending)
		continuation = lexer.continues(line)
	}
	return out.String()
}

const (
	ansiQuote = 1 + iota
	commandSub
	subshell
	shellPattern
)

type copyShellLexer struct {
	stack                  []byte
	wordStart, emptyParens bool
	pending                byte
	joined                 []byte
}

func (l *copyShellLexer) join(bytes string) {
	for i := range len(bytes) {
		if len(l.joined) >= 256 {
			copy(l.joined, l.joined[128:])
			l.joined = l.joined[:128]
			l.joined[0] = 0
		}
		l.joined = append(l.joined, bytes[i])
	}
}

var arrayAssignment = regexp.MustCompile(`(?:^|[ \t\n;&|(])([a-zA-Z_][a-zA-Z0-9_]*\+?=)$`)

func escapedCopyByte(b []byte, i int) bool {
	start := i
	for i > 0 && b[i-1] == '\\' {
		i--
	}
	return (start-i)%2 != 0
}
func (l *copyShellLexer) opensArray() bool {
	if len(l.joined) == 0 || l.joined[len(l.joined)-1] != '=' {
		return false
	}
	m := arrayAssignment.FindSubmatchIndex(l.joined)
	return m != nil && (m[2] == 0 || !escapedCopyByte(l.joined, m[2]-1))
}
func (l *copyShellLexer) inDoubleQuotes() bool {
	for i := len(l.stack) - 2; i >= 0; i-- {
		switch l.stack[i] {
		case '"':
			return true
		case commandSub, subshell, shellPattern:
			return false
		}
	}
	return false
}
func (l *copyShellLexer) continues(line string) bool {
	for i := 0; i < len(line); i++ {
		c := line[i]
		var top byte
		if n := len(l.stack); n > 0 {
			top = l.stack[n-1]
		}
		if c == '\\' && top != '\'' {
			if i+1 == len(line) {
				return true
			}
			l.join(line[i : i+2])
			i++
			l.pending = 0
			l.wordStart = false
			l.emptyParens = false
			continue
		}
		prev := l.pending
		l.pending = 0
		open := byte(0)
		closeContext := false
		separator := false
		switch {
		case top == '\'' || top == ansiQuote || top == 96:
			closeContext = top != ansiQuote && c == top || top == ansiQuote && c == '\''
		case c == '(' && (prev == '$' || prev == '<' || prev == '>'):
			open = commandSub
		case c == '{' && prev == '$':
			open = '}'
		case c == '\'' && prev == '$' && top != '"' && !(top == '}' && l.inDoubleQuotes()):
			open = ansiQuote
		case c == '$':
			l.pending = '$'
		case top == '"' || top == '}':
			closeContext = c == top
			if !closeContext && (c == 96 || c == '"' || c == '\'' && top == '}' && !l.inDoubleQuotes()) {
				open = c
			}
		case c == '\'' || c == '"' || c == 96:
			open = c
		case c == '#' && l.wordStart && top != shellPattern:
			l.join("\n")
			return len(l.stack) > 0
		case c == '(':
			switch {
			case top == shellPattern || !l.wordStart && !l.opensArray():
				open = shellPattern
			case top == commandSub || top == subshell:
				open = subshell
			default:
				separator = true
			}
		case c == ')' && len(l.stack) > 0:
			closeContext = true
		default:
			separator = strings.IndexByte(" \t;&|<>)", c) >= 0
			if c == '<' || c == '>' {
				l.pending = c
			}
		}
		if open != 0 {
			if len(l.stack) >= 16 {
				return false
			}
			n := len(l.joined)
			operator := n > 0 && strings.IndexByte("@?*+!", l.joined[n-1]) >= 0 && !escapedCopyByte(l.joined, n-1)
			l.emptyParens = open == shellPattern && top != shellPattern && !operator
			l.stack = append(l.stack, open)
			l.wordStart = open == commandSub || open == subshell
		} else if closeContext {
			l.stack = l.stack[:len(l.stack)-1]
			l.wordStart = top == subshell || top == shellPattern && l.emptyParens
			l.emptyParens = false
		} else {
			if c != ' ' && c != '\t' {
				l.emptyParens = false
			}
			l.wordStart = separator
		}
		l.join(line[i : i+1])
	}
	l.join("\n")
	l.pending = 0
	l.emptyParens = false
	if n := len(l.stack); n > 0 {
		l.wordStart = l.stack[n-1] == commandSub || l.stack[n-1] == subshell
	}
	return len(l.stack) > 0
}
