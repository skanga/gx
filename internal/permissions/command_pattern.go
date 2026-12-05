package permissions

import (
	"regexp"
	"runtime"
	"strings"
	"unicode/utf8"
)

var assignmentPrefix = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*=`)

// Wildcard rules apply to static command lines. A single-quoted POSIX
// literal may contain spaces and punctuation, including literal * and ?.
func staticCommand(command string, pattern bool, windows bool) bool {
	if command == "" || assignmentPrefix.MatchString(command) || !utf8.ValidString(command) {
		return false
	}
	inWord := false
	for i := 0; i < len(command); i++ {
		c := command[i]
		switch {
		case c == ' ' || c == '\t':
			if i == 0 {
				return false
			}
			inWord = false
			continue
		case c == '\'' && !windows:
			end := strings.IndexByte(command[i+1:], '\'')
			if end < 0 || strings.ContainsAny(command[i+1:i+1+end], "\x00\r\n") {
				return false
			}
			i += end + 1
		case c >= '0' && c <= '9', c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z':
		case strings.IndexByte("_./,:+=@-", c) >= 0:
		case c == '%' && !windows:
		case pattern && (c == '*' || c == '?'):
		default:
			return false
		}
		inWord = true
	}
	return inWord
}

func commandMatches(pattern, command string) bool {
	if !strings.ContainsAny(pattern, "*?") {
		return pattern == command
	}
	windows := runtime.GOOS == "windows"
	if !staticCommand(pattern, true, windows) || !staticCommand(command, false, windows) {
		return false
	}
	return wildcardCommandMatches(pattern, command)
}

// Match bytes as fx does. Only an unquoted star can absorb additional bytes
// on a retry, so matching can restart just after that star outside quotes.
func wildcardCommandMatches(pattern, command string) bool {
	p, c := 0, 0
	star, retry := -1, 0
	quoted := false
	for c < len(command) {
		if p < len(pattern) {
			ch := pattern[p]
			if !quoted && ch == '*' {
				star, retry = p, c
				p++
				continue
			}
			if ch == command[c] || (!quoted && ch == '?') {
				if ch == '\'' {
					quoted = !quoted
				}
				p++
				c++
				continue
			}
		}
		if star < 0 {
			return false
		}
		retry++
		p, c, quoted = star+1, retry, false
	}
	for p < len(pattern) && !quoted && pattern[p] == '*' {
		p++
	}
	return p == len(pattern)
}
