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
	r := bufio.NewReader(io.LimitReader(src, maxSkillHeader+1))
	prefix, err := r.Peek(5)
	if err != nil && err != io.EOF {
		return "", "", false
	}
	first := string(prefix)
	if first != "---" && !strings.HasPrefix(first, "---\n") && first != "---\r\n" {
		return fallback, "", validMetadataName(fallback)
	}
	opening, _ := r.ReadString('\n')
	consumed := len(opening)
	var lines []string
	for consumed <= maxSkillHeader {
		raw, err := r.ReadString('\n')
		consumed += len(raw)
		if consumed > maxSkillHeader || err != nil && err != io.EOF {
			break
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
	return "", "", false
}

func validMetadataName(name string) bool {
	return name != "" && name != "." && name != ".." && len(name) <= 256 && !filepath.IsAbs(name) && !strings.ContainsAny(name, "/\\") && validSkillText(name)
}

func validSkillText(text string) bool {
	return utf8.ValidString(text) && strings.IndexFunc(text, func(r rune) bool { return r < 32 || r == 127 }) < 0
}

func skillScalar(text string) (string, bool) {
	if strings.HasPrefix(text, "|") || strings.HasPrefix(text, ">") {
		return "", false
	}
	if len(text) > 0 && (strings.ContainsRune("'\"", rune(text[0])) || strings.ContainsRune("'\"", rune(text[len(text)-1]))) {
		if len(text) < 2 || text[0] != text[len(text)-1] {
			return "", false
		}
		text = text[1 : len(text)-1]
	}
	return text, validSkillText(text)
}

func parseSkillHeader(lines []string) (string, string, bool) {
	var name, desc string
	var seenName, seenDesc, recognized bool
	for i := 0; i < len(lines); {
		line := lines[i]
		i++
		trim := strings.Trim(line, " \t")
		if trim == "" || trim[0] == '#' {
			continue
		}
		if line[0] == ' ' || line[0] == '\t' {
			if recognized {
				return "", "", false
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
		var ok bool
		switch strings.Trim(key, " \t") {
		case "name":
			if seenName {
				return "", "", false
			}
			name, ok = skillScalar(value)
			if !ok || !validMetadataName(name) {
				return "", "", false
			}
			seenName = true
		case "description":
			if seenDesc {
				return "", "", false
			}
			seenDesc = true
			switch {
			case value == "|" || value == ">" || value == ">-":
				desc, i, ok = skillBlock(lines, i, value)
				recognized = false
			case plainContinuation(lines[i:]):
				desc, i, ok = skillPlain(lines, i, value)
				recognized = false
			default:
				desc, ok = skillScalar(value)
			}
			if !ok {
				return "", "", false
			}
		default:
			recognized = false
		}
	}
	return name, desc, seenName
}

func skillBlock(lines []string, start int, style string) (string, int, bool) {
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
			return "", end, false
		}
		if n == 0 {
			break
		}
		if indent == 0 {
			indent = n
		}
		if n < indent || !validSkillText(line[indent:]) {
			return "", end, false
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
	return out.String(), end, true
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
func skillPlain(lines []string, start int, initial string) (string, int, bool) {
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
					return "", i, false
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
			if ended || !validSkillText(content) || strings.HasSuffix(content, ":") || strings.Contains(content, ": ") || strings.Contains(content, ":\t") {
				return "", end, false
			}
			if out.Len() == 0 {
				if strings.ContainsRune("[]{},&*!|>'\"%@`", rune(content[0])) || strings.ContainsRune("-?:", rune(content[0])) && (len(content) == 1 || content[1] == ' ' || content[1] == '\t') {
					return "", end, false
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
	return out.String(), end, true
}
