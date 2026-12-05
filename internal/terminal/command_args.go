package terminal

import (
	"errors"
	"strings"
	"unicode"
)

// commandArgs recognizes shell quoting without expanding variables or running a shell.
func commandArgs(line string) ([]string, error) {
	var args []string
	var word strings.Builder
	var quote rune
	started := false
	chars := []rune(line)
	for i := 0; i < len(chars); i++ {
		ch := chars[i]
		switch {
		case ch == '\\' && quote != '\'':
			if i+1 == len(chars) {
				return nil, errors.New("incomplete backslash escape")
			}
			if quote == '"' && !strings.ContainsRune("\\`$\"\n", chars[i+1]) {
				word.WriteRune(ch)
				continue
			}
			i++
			if chars[i] == '\n' {
				continue
			}
			started = true
			word.WriteRune(chars[i])
		case quote != 0:
			if ch == quote {
				quote = 0
			} else {
				word.WriteRune(ch)
			}
		case ch == '\'' || ch == '"':
			quote = ch
			started = true
		case unicode.IsSpace(ch):
			if started {
				args = append(args, word.String())
				word.Reset()
				started = false
			}
		default:
			word.WriteRune(ch)
			started = true
		}
	}
	if quote != 0 {
		return nil, errors.New("unterminated quote")
	}
	if started {
		args = append(args, word.String())
	}
	return args, nil
}
