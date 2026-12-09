package workspace

import (
	"bufio"
	"io"
	"path/filepath"
	"strings"
	"unicode/utf8"
)

const maxSkillHeader = 64 << 10

// Only the opening line introduces frontmatter. A skill without it takes
// its directory name, even if its body starts with a very long line.
func readSkillMetadata(src io.Reader, fallback string) (string, string, bool) {
	name, desc, cause := inspectSkillMetadata(src, fallback)
	return name, desc, cause == ""
}

func inspectSkillMetadata(src io.Reader, fallback string) (string, string, string) {
	r := bufio.NewReader(io.LimitReader(src, maxSkillHeader+1))
	prefix, err := r.Peek(5)
	if err != nil && err != io.EOF {
		return "", "", "unreadable"
	}
	first := string(prefix)
	if first != "---" && !strings.HasPrefix(first, "---\n") && first != "---\r\n" {
		return fallback, "", skillNameCause(fallback)
	}
	opening, _ := r.ReadString('\n')
	consumed := len(opening)
	var lines []string
	for consumed <= maxSkillHeader {
		raw, err := r.ReadString('\n')
		consumed += len(raw)
		if consumed > maxSkillHeader {
			return "", "", "frontmatter_too_long"
		}
		if err != nil && err != io.EOF {
			return "", "", "unreadable"
		}
		line := raw
		if strings.HasSuffix(line, "\n") {
			line = strings.TrimSuffix(strings.TrimSuffix(line, "\n"), "\r")
		}
		if line == "---" {
			return parseSkillHeader(lines)
		}
		if err == io.EOF {
			break
		}
		lines = append(lines, line)
	}
	return "", "", "missing_closing_delimiter"
}

func skillNameCause(name string) string {
	switch {
	case name == "":
		return "missing_name"
	case len(name) > 256:
		return "name_too_long"
	}
	if cause := skillTextCause(name); cause != "" {
		return cause
	}
	if name == "." || name == ".." || filepath.IsAbs(name) || strings.ContainsAny(name, `/\`) {
		return "invalid_name"
	}
	return ""
}

func skillTextCause(text string) string {
	if !utf8.ValidString(text) {
		return "invalid_utf8"
	}
	if strings.IndexFunc(text, func(r rune) bool { return r < 32 || r == 127 }) >= 0 {
		return "control_byte"
	}
	return ""
}

func skillScalar(text string) (string, string) {
	if strings.HasPrefix(text, "|") || strings.HasPrefix(text, ">") {
		return "", "unsupported_multiline"
	}
	if len(text) > 0 && (strings.ContainsRune("'\"", rune(text[0])) || strings.ContainsRune("'\"", rune(text[len(text)-1]))) {
		if len(text) < 2 || text[0] != text[len(text)-1] {
			return "", "malformed_quote"
		}
		text = text[1 : len(text)-1]
	}
	return text, ""
}

func parseSkillHeader(lines []string) (string, string, string) {
	var name, desc string
	var seenName, seenDesc, recognized, inlineDesc bool
	for i := 0; i < len(lines); {
		line := lines[i]
		i++
		trim := strings.Trim(line, " \t")
		if trim == "" || trim[0] == '#' {
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			if recognized {
				return "", "", "unsupported_multiline"
			}
			continue
		}
		key, value, found := strings.Cut(trim, ":")
		if !found {
			recognized = false
			continue
		}
		value = strings.Trim(value, " \t")
		recognized = true
		var cause string
		switch strings.Trim(key, " \t") {
		case "name":
			if seenName {
				return "", "", "duplicate_recognized_key"
			}
			name, cause = skillScalar(value)
			if cause != "" {
				return "", "", cause
			}
			seenName = true
		case "description":
			if seenDesc {
				return "", "", "duplicate_recognized_key"
			}
			seenDesc = true
			switch {
			case value == "|" || value == ">" || value == ">-":
				desc, i, cause = skillBlock(lines, i, value)
				recognized = false
			case plainContinuation(lines[i:]):
				desc, i, cause = skillPlain(lines, i, value)
				recognized = false
			default:
				inlineDesc = true
				desc, cause = skillScalar(value)
			}
			if cause != "" {
				return "", "", cause
			}
		default:
			recognized = false
		}
	}
	if cause := skillNameCause(name); cause != "" {
		return "", "", cause
	}
	if inlineDesc {
		return name, desc, skillTextCause(desc)
	}
	return name, desc, ""
}

func skillBlock(lines []string, start int, style string) (string, int, string) {
	end := start
	indent := 0
	last := start
	for ; end < len(lines); end++ {
		line := lines[end]
		if strings.Trim(line, " \t") == "" {
			continue
		}
		n := len(line) - len(strings.TrimLeft(line, " "))
		if line[n] == '\t' {
			return "", end, "unsupported_multiline"
		}
		if n == 0 {
			break
		}
		if indent == 0 {
			indent = n
		}
		if n < indent {
			return "", end, "unsupported_multiline"
		}
		if cause := skillTextCause(line[indent:]); cause != "" {
			return "", end, cause
		}
		last = end + 1
	}
	var out strings.Builder
	prev := false
	for i, line := range lines[start:last] {
		present := strings.Trim(line, " \t") != ""
		if i > 0 {
			if style != "|" && prev && present {
				out.WriteByte(' ')
			} else {
				out.WriteByte('\n')
			}
		}
		if present {
			out.WriteString(line[indent:])
		}
		prev = present
	}
	if last > start && style != ">-" {
		out.WriteByte('\n')
	}
	return out.String(), end, ""
}

func plainContinuation(lines []string) bool {
	for _, line := range lines {
		trim := strings.Trim(line, " \t")
		if trim != "" && strings.TrimLeft(line, " ")[0] != '#' {
			return line[0] == ' '
		}
	}
	return false
}

// A plain description ends at the next top-level key. Space before a '#'
// starts a comment, while a fragment inside a URL remains part of the text.
func skillPlain(lines []string, start int, initial string) (string, int, string) {
	var out strings.Builder
	blank := 0
	ended := false
	end := start
	for i := start - 1; i < len(lines); i++ {
		text := initial
		if i >= start {
			line := lines[i]
			text = strings.Trim(line, " \t")
			if text != "" && line[0] != '#' && line[0] != ' ' {
				if line[0] == '\t' || !strings.Contains(line, ":") {
					return "", i, "unsupported_multiline"
				}
				break
			}
			end = i + 1
		}
		if text == "" {
			if out.Len() > 0 {
				blank++
			}
			continue
		}
		content := text
		for k := 0; k < len(text); k++ {
			if text[k] == '#' && (k == 0 || text[k-1] == ' ' || text[k-1] == '\t') {
				content = strings.TrimRight(text[:k], " \t")
				break
			}
		}
		if content != "" {
			if ended {
				return "", end, "unsupported_multiline"
			}
			if cause := skillTextCause(content); cause != "" {
				return "", end, cause
			}
			if strings.HasSuffix(content, ":") || strings.Contains(content, ": ") || strings.Contains(content, ":\t") {
				return "", end, "unsupported_multiline"
			}
			if out.Len() == 0 {
				if strings.ContainsRune("[]{},&*!|>'\"%@`", rune(content[0])) || strings.ContainsRune("-?:", rune(content[0])) && (len(content) == 1 || content[1] == ' ' || content[1] == '\t') {
					return "", end, "unsupported_multiline"
				}
			} else if blank > 0 {
				out.WriteString(strings.Repeat("\n", blank))
			} else {
				out.WriteByte(' ')
			}
			out.WriteString(content)
			blank = 0
		}
		if content != text && out.Len() > 0 {
			ended = true
		}
	}
	return out.String(), end, ""
}
