package terminal

import (
	"path"
	"regexp"
	"strings"
)

// Keep the original output in the transcript. Only the compact row uses
// this diagnostic, which follows fx's verdictLine and commandMessage.
func commandDiagnostic(command, output string) string {
	output = plainCommandOutput(output)
	if output == "" {
		return ""
	}
	programs := map[string]bool{"sh": true, "bash": true, "zsh": true, "dash": true, "ksh": true}
	steps := shellStepList{functions: map[string]bool{}, variables: map[string]string{}, programs: programs}
	steps.parse(command, 0)
	var reported, named, last string
	for rest := output; rest != ""; {
		var line string
		line, rest, _ = strings.Cut(rest, "\n")
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		last = line
		// Go prints a suite heading and trailing FAIL lines around the assertion.
		if programs["go"] && (strings.HasPrefix(line, "--- FAIL") || line == "FAIL" || strings.HasPrefix(line, "FAIL\t")) {
			continue
		}
		if programs["go"] && strings.Contains(line, "_test.go:") && strings.Contains(line, "want ") {
			return commandMessage(line)
		}
		if mentions, reports := failureWord(line); reports {
			return commandMessage(line)
		} else if mentions && named == "" {
			named = line
		}
		if speaker, msg, ok := strings.Cut(line, ":"); ok && msg != "" && !strings.ContainsAny(speaker, " \t") && programs[path.Base(speaker)] {
			reported = line
		}
	}
	if reported != "" {
		return commandMessage(reported)
	}
	if named != "" {
		return commandMessage(named)
	}
	if heading := lastListHeading(output); heading != "" {
		return commandMessage(heading)
	}
	return commandMessage(last)
}

var failurePattern = regexp.MustCompile(`(?i)(error|fail)(ures|ure|ing|ed|s)?`)
var errorLabel = regexp.MustCompile(`(?i)(^|: | - )(error|fatal)(\[[^\]]*\]| [a-z0-9_]+)?: [ \t]*`)

func diagnosticNameByte(c byte) bool {
	return c == '_' || 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9'
}

// An error in an identifier or a dotted name is usually printed source.
// A leading failure word or a label ending in a colon reports a problem.
func failureWord(line string) (named, reports bool) {
	for offset := 0; offset < len(line); {
		match := failurePattern.FindStringIndex(line[offset:])
		if match == nil {
			break
		}
		start, end := offset+match[0], offset+match[1]
		offset = end
		if start > 0 && diagnosticNameByte(line[start-1]) {
			prev := line[start-1]
			if !(line[start] >= 'A' && line[start] <= 'Z' && (prev >= 'a' && prev <= 'z' || prev >= '0' && prev <= '9')) {
				continue
			}
		}
		if end < len(line) && (diagnosticNameByte(line[end]) || line[end] == '.' && end+1 < len(line) && diagnosticNameByte(line[end+1])) {
			continue
		}
		if start == 0 || end < len(line) && line[end] == ':' {
			return true, true
		}
		named = true
	}
	return named, false
}

func lastListHeading(output string) string {
	lines := 0
	indented := false
	for len(output) > 0 {
		i := strings.LastIndexByte(output, '\n')
		raw := output[i+1:]
		output = output[:max(i, 0)]
		line := strings.TrimSpace(raw)
		if line == "" {
			continue
		}
		nextIndented := indented
		indented = raw[0] == ' ' || raw[0] == '\t'
		if lines >= 2 && !indented && !nextIndented && strings.HasSuffix(line, ":") && !strings.ContainsAny(line, "(=") {
			if heading := strings.TrimSpace(line[:len(line)-1]); heading != "" {
				return heading
			}
		}
		if strings.ContainsAny(line[len(line)-1:], ".!?") {
			break
		}
		lines++
	}
	return ""
}

func commandMessage(line string) string {
	line = strings.TrimSpace(line)
	if m := errorLabel.FindStringIndex(line); m != nil && m[1] < len(line) {
		line = line[m[1]:]
	}
	for {
		prefix, after, ok := strings.Cut(line, ": ")
		after = strings.TrimLeft(after, " \t")
		if !ok || prefix == "" || strings.ContainsAny(prefix, " \t") || !strings.ContainsAny(after, " \t") {
			return line
		}
		line = after
	}
}

// Strip terminal controls before looking for diagnostic words. In particular,
// a hyperlink's destination must never become part of a failure summary.
func plainCommandOutput(text string) string {
	if !strings.Contains(text, "\x1b") {
		return text
	}
	var b strings.Builder
	for len(text) > 0 {
		before, rest, ok := strings.Cut(text, "\x1b")
		b.WriteString(before)
		if !ok || rest == "" {
			break
		}
		text = rest[1:]
		switch rest[0] {
		case '[':
			for len(text) > 0 {
				c := text[0]
				text = text[1:]
				if c >= 0x40 && c <= 0x7e {
					break
				}
			}
		case ']', 'P', 'X', '^', '_':
			for len(text) > 0 {
				if strings.HasPrefix(text, "\x1b\\") {
					text = text[2:]
					break
				}
				c := text[0]
				text = text[1:]
				if c == '\a' {
					break
				}
			}
		default:
			if rest[0] >= 0x20 && rest[0] <= 0x2f {
				for len(text) > 0 && text[0] >= 0x20 && text[0] <= 0x2f {
					text = text[1:]
				}
				if len(text) > 0 && text[0] >= 0x30 && text[0] <= 0x7e {
					text = text[1:]
				}
			}
		}
	}
	return b.String()
}
