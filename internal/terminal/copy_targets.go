package terminal

import (
	"regexp"
	"strconv"
	"strings"
)

type copyTarget struct{ name, text string }

type copyScanner struct {
	targets []copyTarget
	used    map[string]bool
	next    map[string]int
}

func copyTargets(replies []string) []copyTarget {
	scan := copyScanner{used: map[string]bool{}, next: map[string]int{}}
	latest := ""
	if len(replies) > 0 {
		latest = replies[0]
	}
	scan.add("all", "", latest)
	for _, reply := range replies {
		scan.scan(reply, 0)
	}
	return scan.targets
}

var copyWords = regexp.MustCompile("[a-zA-Z0-9]+")

func (s *copyScanner) add(kind, label, text string) {
	if len(s.targets) >= 1000 {
		return
	}
	name := kind
	for _, word := range copyWords.FindAllString(label, 4) {
		if len(name)+2 > 48 {
			break
		}
		name += "_" + strings.ToLower(word[:min(len(word), 47-len(name))])
	}
	base := name
	group := base[:min(len(base), 26)]
	for s.used[name] {
		n := max(2, s.next[group])
		s.next[group] = n + 1
		suffix := "_" + strconv.Itoa(n)
		name = strings.TrimRight(base[:min(len(base), 48-len(suffix))], "_") + suffix
	}
	s.used[name] = true
	s.targets = append(s.targets, copyTarget{name, text})
}

func copyLine(raw string) string {
	if line, ok := strings.CutSuffix(raw, "\n"); ok {
		return strings.TrimSuffix(line, "\r")
	}
	return raw
}
func copyIndent(line string) int                { return len(line) - len(strings.TrimLeft(line, " \t")) }
func stripCopyIndent(line string, n int) string { return line[min(n, copyIndent(line)):] }

var copyList = regexp.MustCompile(`^[ \t]*(?:[-*+•]|[0-9]{1,9}[.)])[ \t]`)
var copyHeading = regexp.MustCompile(`^ {0,3}#{1,6} `)
var copyFootnote = regexp.MustCompile(`^\[\^([^\]]+)\]:[ \t]*(\S.*)$`)
var copyRule = regexp.MustCompile(`^[ \t]*(?:(?:-[ \t]*){3,}|(?:\*[ \t]*){3,}|(?:_[ \t]*){3,})$`)
var copyUnderline = regexp.MustCompile(`^[ \t]*(?:(?:=[ \t]*)+|(?:-[ \t]*)+)$`)
var copyDefinition = regexp.MustCompile(`^:[ \t]+\S`)
var copySeparator = regexp.MustCompile(`^[-|: \t]+$`)

func copyPipe(line string) bool {
	escaped := false
	for _, c := range line {
		if c == '|' && !escaped {
			return true
		}
		escaped = c == '\\' && !escaped
	}
	return false
}

func copyFence(line string) (marker, info string) {
	line = strings.TrimLeft(line, " \t")
	if len(line) < 3 || line[0] != 96 && line[0] != '~' {
		return "", ""
	}
	i := 1
	for i < len(line) && line[i] == line[0] {
		i++
	}
	if i < 3 {
		return "", ""
	}
	return line[:i], strings.TrimSpace(line[i:])
}
func closesCopyFence(line, open string) bool {
	m, info := copyFence(line)
	return m != "" && m[0] == open[0] && len(m) >= len(open) && info == ""
}
func copyQuote(line string) (string, bool) {
	body, ok := strings.CutPrefix(strings.TrimLeft(line, " "), ">")
	return strings.TrimPrefix(body, " "), ok && (body == "" || body[0] == ' ')
}

func copyListBody(line string, col int) string {
	body := line[col:]
	if len(body) >= 3 && body[0] == '[' && body[2] == ']' && strings.ContainsRune(" xX", rune(body[1])) && (len(body) == 3 || body[3] == ' ') {
		return strings.TrimPrefix(body[3:], " ")
	}
	return body
}

func startsCopyBlock(lines []string, i int) bool {
	line := copyLine(lines[i])
	m, _ := copyFence(line)
	_, quoted := copyQuote(line)
	return m != "" || quoted || copyHeading.MatchString(line) || copyList.MatchString(line) || copyRule.MatchString(line) || copyFootnote.MatchString(line) || copyPipe(line) ||
		i+1 < len(lines) && copyIndent(line) == 0 && (copyUnderline.MatchString(copyLine(lines[i+1])) || copyDefinition.MatchString(copyLine(lines[i+1])))
}

func (s *copyScanner) scan(src string, depth int) {
	if depth > 16 || src == "" || len(s.targets) >= 1000 {
		return
	}
	lines := strings.SplitAfter(src, "\n")
	if lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	previousBlank := true
	for i := 0; i < len(lines) && len(s.targets) < 1000; {
		start := i
		line := copyLine(lines[i])
		i++
		wasBlank := previousBlank
		previousBlank = strings.Trim(line, " \t\r") == ""
		if previousBlank {
			continue
		}
		marker, info := copyFence(line)
		list := copyList.FindString(line)
		quote, quoted := copyQuote(line)
		note := copyFootnote.FindStringSubmatch(line)
		switch {
		case wasBlank && (strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "\t")) && (list == "" || strings.HasPrefix(strings.TrimSpace(list), "+")):
			end := i
			for i < len(lines) {
				l := copyLine(lines[i])
				if strings.TrimSpace(l) != "" {
					if !strings.HasPrefix(l, "    ") && !strings.HasPrefix(l, "\t") {
						break
					}
					end = i + 1
				}
				i++
			}
			i = end
			var buf strings.Builder
			for _, raw := range lines[start:end] {
				if strings.TrimSpace(raw) != "" {
					if raw[0] == '\t' {
						raw = raw[1:]
					} else {
						raw = raw[4:]
					}
				}
				buf.WriteString(raw)
			}
			s.add("code", line, buf.String())
		case note != nil:
			var inner strings.Builder
			inner.WriteString(note[2] + lines[start][len(line):])
			for i < len(lines) && (strings.HasPrefix(lines[i], "  ") || strings.HasPrefix(lines[i], "\t")) {
				body := strings.TrimPrefix(lines[i], "  ")
				if body == lines[i] {
					body = body[1:]
				}
				inner.WriteString(body)
				i++
			}
			if depth == 0 {
				s.add("footnote", note[1], strings.Join(lines[start:i], ""))
			}
			s.scan(inner.String(), depth+1)
		case marker != "":
			var buf strings.Builder
			for i < len(lines) && !closesCopyFence(copyLine(lines[i]), marker) {
				buf.WriteString(stripCopyIndent(lines[i], copyIndent(line)))
				i++
			}
			if i < len(lines) {
				i++
			}
			lang, _, _ := strings.Cut(strings.ReplaceAll(info, "\t", " "), " ")
			s.addCode(lang, buf.String())
		case quoted:
			var inner strings.Builder
			lazy := false
			fence := ""
			label := quote
			for j := start; j < len(lines); j++ {
				l := copyLine(lines[j])
				body, ok := copyQuote(l)
				if !ok {
					if !lazy || strings.TrimSpace(l) == "" || startsCopyBlock(lines, j) {
						break
					}
					body = l
				}
				if label == "" {
					label = body
				}
				inner.WriteString(body + lines[j][len(l):])
				trim := body
				if prefix := copyList.FindString(trim); prefix != "" {
					trim = copyListBody(trim, len(prefix))
				}
				if fence != "" {
					if closesCopyFence(trim, fence) {
						fence = ""
					}
					lazy = false
				} else {
					fence, _ = copyFence(trim)
					lazy = strings.TrimSpace(body) != "" && fence == "" && !startsCopyBlock([]string{trim}, 0)
				}
				i = j + 1
			}
			if depth == 0 {
				s.add("quote", label, strings.Join(lines[start:i], ""))
			}
			s.scan(inner.String(), depth+1)
		case copyPipe(line) && !listOwnsCopyPipe(list, line, lines[i:]):
			size := len(line) + 1
			for i < len(lines) && copyPipe(copyLine(lines[i])) && size+len(copyLine(lines[i]))+1 <= 32768 {
				size += len(copyLine(lines[i])) + 1
				i++
			}
			kind := "paragraph"
			if i-start > 1 && copySeparator.MatchString(copyLine(lines[start+1])) && strings.Contains(lines[start+1], "-") {
				kind = "table"
			}
			if depth == 0 || kind == "table" {
				s.add(kind, line, strings.Join(lines[start:i], ""))
			}
		case copyRule.MatchString(line):
			if depth == 0 {
				s.add("thematic_break", "", lines[start])
			}
		case list != "":
			i = copyListEnd(lines, start, list)
			s.add("list", copyListBody(line, len(list)), strings.Join(lines[start:i], ""))
			s.scan(unwrapCopyList(lines[start:i]), depth+1)
		case copyHeading.MatchString(line):
			s.add("heading", line, lines[start])
		case i < len(lines) && copyIndent(line) == 0 && !copyUnderline.MatchString(line) && copyUnderline.MatchString(copyLine(lines[i])):
			i++
			s.add("heading", line, strings.Join(lines[start:i], ""))
		case i < len(lines) && copyIndent(line) == 0 && copyDefinition.MatchString(copyLine(lines[i])):
			for i < len(lines) && copyDefinition.MatchString(copyLine(lines[i])) && !copyPipe(copyLine(lines[i])) {
				i++
			}
			if i == start+1 {
				i++
			}
			if depth == 0 {
				s.add("definition", line, strings.Join(lines[start:i], ""))
			}
		default:
			for i < len(lines) && strings.TrimSpace(lines[i]) != "" && !startsCopyBlock(lines, i) {
				i++
			}
			if depth == 0 {
				s.add("paragraph", line, strings.Join(lines[start:i], ""))
			}
		}
	}
}
func listOwnsCopyPipe(prefix, line string, rest []string) bool {
	if prefix == "" {
		return false
	}
	body := copyListBody(line, len(prefix))
	m, _ := copyFence(body)
	_, q := copyQuote(body)
	return m != "" || q || copyList.MatchString(body) || strings.HasPrefix(strings.TrimSpace(body), "|") ||
		len(rest) > 0 && copyIndent(rest[0]) >= len(prefix) && copySeparator.MatchString(copyLine(rest[0])) && copyPipe(rest[0]) && strings.Contains(rest[0], "-")
}

func copyListEnd(lines []string, start int, marker string) int {
	type level struct{ indent, column int }
	base := copyIndent(lines[start])
	levels := []level{{base, len(marker)}}
	fence, _ := copyFence(copyListBody(copyLine(lines[start]), len(marker)))
	i := start + 1
	for i < len(lines) {
		j := i
		for j < len(lines) && strings.Trim(lines[j], " \t\r\n") == "" {
			j++
		}
		if j == len(lines) {
			if fence != "" {
				return j
			}
			break
		}
		line := copyLine(lines[j])
		indent := copyIndent(line)
		if fence != "" {
			if indent < levels[len(levels)-1].column {
				return j
			}
			if closesCopyFence(line, fence) {
				fence = ""
			}
		} else if prefix := copyList.FindString(line); prefix != "" {
			if indent < base {
				break
			}
			for len(levels) > 0 && levels[len(levels)-1].indent >= indent {
				levels = levels[:len(levels)-1]
			}
			levels = append(levels, level{indent, len(prefix)})
			fence, _ = copyFence(copyListBody(line, len(prefix)))
		} else {
			for len(levels) > 1 && indent < levels[len(levels)-1].column && indent >= levels[len(levels)-2].column {
				levels = levels[:len(levels)-1]
			}
			if indent >= levels[len(levels)-1].column {
				fence, _ = copyFence(line)
			} else if j != i || startsCopyBlock(lines, j) {
				break
			}
		}
		i = j + 1
	}
	return i
}

func unwrapCopyList(lines []string) string {
	var out strings.Builder
	base := copyIndent(lines[0])
	column, fenceColumn := 0, 0
	fence := ""
	for i, raw := range lines {
		line := copyLine(raw)
		body := stripCopyIndent(line, column)
		if fence != "" {
			body = stripCopyIndent(line, fenceColumn)
			if closesCopyFence(line, fence) {
				fence = ""
			}
		} else if prefix := copyList.FindString(line); prefix != "" && copyIndent(line) == base {
			column = len(prefix)
			body = copyListBody(line, column)
			fence, _ = copyFence(body)
			if fence != "" {
				fenceColumn = len(line) - len(body)
				if fenceColumn > column {
					padding := copyIndent(body)
					fenceColumn += padding
					body = body[padding:]
					for _, next := range lines[i+1:] {
						if closesCopyFence(copyLine(next), fence) {
							break
						}
						if strings.Trim(next, " \t\r\n") != "" {
							fenceColumn = min(fenceColumn, copyIndent(next))
						}
					}
					fenceColumn = max(column, fenceColumn)
				}
			}
		}
		out.WriteString(body)
		out.WriteString(raw[len(line):])
	}
	return out.String()
}
