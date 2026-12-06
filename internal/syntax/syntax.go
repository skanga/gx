// Package syntax colors code fences with the language profiles used by fx.
package syntax

import (
	"encoding/json"
	"regexp"
	"strings"
)

type profile struct {
	aliases, comments, blockStart, blockEnd, quotes, keywords, literals string
	foldCase, variables, plainNumbers                                   bool
}

var languages = func() map[string]*profile {
	names := map[string]*profile{}
	for i := range profiles {
		p := &profiles[i]
		for _, alias := range strings.Fields(p.aliases) {
			names[alias] = p
		}
	}
	return names
}()

// Painter tracks syntax state for a single fenced block.
type Painter struct {
	Palette
	profile   *profile
	inComment bool
}

func (palette Palette) Painter(label string) Painter {
	return Painter{Palette: palette, profile: languages[strings.ToLower(label)]}
}

func New(label string, light bool) Painter {
	return Builtin(light).Painter(label)
}

var (
	typeAssertion = regexp.MustCompile(`\} as [A-Z]`)
	sqlFrom       = regexp.MustCompile(`(?i)\bfrom\b`)
	variable      = regexp.MustCompile(`^\$(\{[^}]*\}|[a-zA-Z_][a-zA-Z_$0-9]*|[0-9?#@*!$])`)
)

// Infer follows fx's ordered detection rules for fences without an info string.
func Infer(code string) string {
	s := strings.TrimSpace(code)
	line, _, _ := strings.Cut(s, "\n")
	line = strings.TrimSpace(line)
	switch {
	case typeAssertion.MatchString(s):
		return "ts"
	case (strings.HasPrefix(s, "{") || strings.HasPrefix(s, "[")) && json.Valid([]byte(s)):
		return "json"
	case strings.HasPrefix(line, "#!") && (strings.Contains(line, "bash") || strings.Contains(line, "zsh") || strings.Contains(line, "/sh")):
		return "sh"
	case (strings.HasPrefix(line, "class ") || strings.HasPrefix(line, "def ")) && strings.HasSuffix(line, ":"):
		return "python"
	case strings.HasPrefix(strings.ToLower(line), "select ") && sqlFrom.MatchString(s):
		return "sql"
	case strings.HasPrefix(strings.ToLower(line), "from "):
		return "dockerfile"
	case strings.HasPrefix(line, "package ") && strings.Contains(s, "\nfunc "):
		return "go"
	case (strings.HasPrefix(line, "fn ") || strings.HasPrefix(line, "pub fn ")) && (strings.Contains(s, "let ") || strings.Contains(s, "println!") || strings.Contains(line, "->")):
		return "rust"
	case strings.HasPrefix(line, "diff --git ") || strings.HasPrefix(line, "@@ ") || strings.HasPrefix(line, "--- ") && strings.Contains(s, "\n+++ "):
		return "diff"
	}
	return ""
}

func member(list, word string) bool {
	for list != "" {
		var first string
		first, list, _ = strings.Cut(list, " ")
		if first == word {
			return true
		}
	}
	return false
}
func digit(b byte) bool         { return b >= '0' && b <= '9' }
func ident(b byte) bool         { return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b == '_' || b == '$' }
func word(b byte) bool          { return ident(b) || digit(b) }
func has(s string, b byte) bool { return strings.IndexByte(s, b) >= 0 }

const reset = "\x1b[39m"
const operators = "&|;<>*"

func redirectDescriptor(s string, start, end int) bool {
	if end < len(s) && has("<>", s[end]) {
		return true
	}
	if start > 0 && has("<>", s[start-1]) {
		return true
	}
	return start >= 2 && s[start-1] == '&' && has("<>", s[start-2])
}

func (p Painter) styled(b *strings.Builder, style, token string) {
	if style != "" {
		b.WriteString(style)
	}
	b.WriteString(token)
	if style != "" {
		b.WriteString(p.closeStyle(style))
	}
}

func (p Painter) diff(line string) string {
	style := ""
	switch {
	case strings.HasPrefix(line, "+++") || strings.HasPrefix(line, "---"):
		style = p.comment
	case strings.HasPrefix(line, "+"):
		style = p.added
	case strings.HasPrefix(line, "-"):
		style = p.removed
	case strings.HasPrefix(line, "@@"):
		style = p.keyword
	default:
		for _, prefix := range []string{"diff ", "index ", "new file", "deleted file", "similarity", "rename "} {
			if strings.HasPrefix(line, prefix) {
				style = p.comment
				break
			}
		}
	}
	if style == "" {
		return line
	}
	return style + line + p.closeStyle(style)
}

func quotedEnd(s string) int {
	for i := 1; i < len(s); i++ {
		switch s[i] {
		case '\\':
			i++
		default:
			if s[i] == s[0] {
				return i + 1
			}
		}
	}
	return len(s)
}

func (p Painter) quoted(out *strings.Builder, s string) {
	if !p.profile.variables || s[0] != '"' {
		p.styled(out, p.literal, s)
		return
	}
	limit := len(s)
	closed := limit >= 2 && s[limit-1] == '"'
	if closed {
		limit--
	}
	start := 0
	for i := 1; i < limit; i++ {
		if s[i] != '$' || s[i-1] == '\\' {
			continue
		}
		end := variable.FindString(s[i:limit])
		if strings.HasPrefix(s[i:limit], "$(") {
			end = "$("
		}
		if end == "" {
			continue
		}
		if start < i {
			p.styled(out, p.literal, s[start:i])
		}
		p.styled(out, p.variable, end)
		i += len(end) - 1
		start = i + 1
	}
	if start < limit {
		p.styled(out, p.literal, s[start:limit])
	}
	if closed {
		p.styled(out, p.literal, s[limit:])
	}
}

// Line accepts one already terminal-sanitized line, carrying open block
// comments across calls and closing the foreground color before each newline.
func (p *Painter) Line(s string) string {
	lang := p.profile
	if p.disabled || lang == nil || lang == languages["text"] {
		return s
	}
	if lang == languages["diff"] {
		return p.diff(s)
	}
	shell := lang == languages["sh"]
	command := shell
	var out strings.Builder
	for i := 0; i < len(s); {
		c := s[i]
		end := i + 1
		style := ""
		switch {
		case p.inComment || lang.blockStart != "" && strings.HasPrefix(s[i:], lang.blockStart):
			start := i
			if !p.inComment {
				start += len(lang.blockStart)
			}
			n := strings.Index(s[start:], lang.blockEnd)
			p.inComment = n < 0
			end = len(s)
			if n >= 0 {
				end = start + n + len(lang.blockEnd)
			}
			style = p.comment
		case lineComment(s[i:], lang.comments):
			end = len(s)
			style = p.comment
		case has(lang.quotes, c):
			end = i + quotedEnd(s[i:])
			p.quoted(&out, s[i:end])
			i = end
			command = false
			continue
		case digit(c) && (i == 0 || !word(s[i-1])) && !(i >= 2 && s[i-1] == '-' && word(s[i-2])):
			for end < len(s) && (word(s[end]) && s[end] != '$' || s[end] == '.') {
				end++
			}
			if !lang.plainNumbers || shell && redirectDescriptor(s, i, end) {
				style = p.number
			}
		case shell && strings.HasPrefix(s[i:], "$("):
			p.styled(&out, p.operator, "$(")
			i += 2
			command = true
			continue
		case c == '$' && lang.variables && variable.MatchString(s[i:]):
			end = i + len(variable.FindString(s[i:]))
			style = p.variable
		case shell && c == '~' && (i == 0 || has(" \t(&|;<>*`", s[i-1])) && end < len(s) && (word(s[end]) || s[end] == '/'):
			style = p.variable
		case shell && c == '-' && (i == 0 || has(" \t"+operators, s[i-1])) && end < len(s) && (word(s[end]) || s[end] == '-'):
			for end < len(s) && (word(s[end]) || s[end] == '-') {
				end++
			}
			style = p.number
		case shell && has(operators, c):
			for end < len(s) && has(operators, s[end]) {
				end++
			}
			p.styled(&out, p.operator, s[i:end])
			command = !strings.ContainsAny(s[i:end], "<>")
			i = end
			continue
		case shell && c == '`':
			out.WriteByte(c)
			command = true
			i++
			continue
		case ident(c):
			for end < len(s) && word(s[end]) {
				end++
			}
			token := s[i:end]
			if lang.foldCase {
				token = strings.ToLower(token)
			}
			if i == 0 || s[i-1] != '/' {
				switch {
				case shell && command:
					command = member("if then elif else while until do", token)
					style = p.function
					if command {
						style = p.keyword
					}
					p.styled(&out, style, s[i:end])
					i = end
					continue
				case shell:
					// Arguments are ordinary words.
				case member(lang.keywords, token):
					style = p.keyword
				case member(lang.literals, token):
					style = p.constant
				case lang.keywords != "" || lang.literals != "":
					if p.call != "" && end < len(s) && s[end] == '(' {
						style = p.call
					} else if s[i] >= 'A' && s[i] <= 'Z' && strings.ContainsAny(s[i+1:end], "abcdefghijklmnopqrstuvwxyz") {
						style = p.typeName
					}
				}
			}
		case !shell && has("(){}[],;.:", c):
			style = p.punctuation
		}
		p.styled(&out, style, s[i:end])
		if c != ' ' && c != '\t' {
			command = false
		}
		i = end
	}
	return out.String()
}

func lineComment(s, prefixes string) bool {
	for prefixes != "" {
		var prefix string
		prefix, prefixes, _ = strings.Cut(prefixes, " ")
		if strings.HasPrefix(s, prefix) {
			return true
		}
	}
	return false
}
