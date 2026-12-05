package main

import (
	"fmt"
	"io"
	"net/url"
	"strings"
	"unicode"
	"unicode/utf8"

	"gx/internal/syntax"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/extension"
	tableast "github.com/yuin/goldmark/extension/ast"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
)

var askMarkdown = goldmark.New(goldmark.WithExtensions(extension.Table, extension.Strikethrough))

// Commit output once, so terminal scrollback survives resize and interruption.
// Hold potential block markers and open inline spans until they can be parsed.
type markdownStream struct {
	out           io.Writer
	color         bool
	width         func() int
	pending       strings.Builder
	start         int
	previous      rune
	fence         string
	code          syntax.Painter
	unlabeled     bool
	unlabeledCode strings.Builder
	light         bool
	table         strings.Builder
	prose         bool
	partial       bool
}

func (m *markdownStream) columns() int {
	if m.width != nil {
		if n := m.width(); n > 0 {
			return n
		}
	}
	return 80
}

func safeMarkdownText(value string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, value)
}

func (m *markdownStream) push(chunk string) {
	chunk = safeMarkdownText(chunk)
	for chunk != "" {
		head, tail, ended := strings.Cut(chunk, "\n")
		m.pending.WriteString(head)
		if ended {
			m.line()
			chunk = tail
		} else {
			m.preview()
			break
		}
	}
}

func (m *markdownStream) preview() {
	rest := m.pending.String()[m.start:]
	if rest == "" || m.fence != "" {
		return
	}
	if !m.prose {
		if mayStartMarkdownBlock(rest) {
			return
		}
		m.flushTable()
		m.prose = true
	}
	// Plain words stream immediately. Leave a partial span in the buffer so
	// markers never flash on screen while the closing delimiter is in flight.
	end := strings.IndexAny(rest, "*_~`[!<\\&")
	if end < 0 {
		end = len(rest)
	}
	if end > 0 {
		fmt.Fprint(m.out, rest[:end])
		m.consume(rest[:end])
		rest = rest[end:]
	}
	// Parse long unfinished spans once at line end.
	if len(rest) == 0 || len(rest) > 8192 {
		return
	}
	end = strings.LastIndexAny(rest, " \t")
	if end <= 0 {
		return
	}
	src := rest[:end]
	plain := inlineAfter(src, false, m.previous)
	if strings.ContainsAny(plain, "*_~`[!<\\&") {
		return
	}
	fmt.Fprint(m.out, inlineAfter(src, m.color, m.previous))
	m.consume(src)
}

func (m *markdownStream) consume(src string) {
	m.partial = true
	m.previous, _ = utf8.DecodeLastRuneInString(src)
	m.start += len(src)
	if m.start == m.pending.Len() {
		m.pending.Reset()
		m.start = 0
	}
}

func mayStartMarkdownBlock(s string) bool {
	switch s[0] {
	case ' ', '\t', '#', '|':
		return true
	case '+', '-', '*':
		return len(s) == 1 || s[1] == ' ' || strings.Trim(s, s[:1]) == ""
	case '_', '~', '`':
		return strings.Trim(s, s[:1]) == "" || fenceRun(s) != ""
	}
	return false
}

func fenceRun(s string) string {
	if len(s) < 3 || (s[0] != '~' && s[0] != '`') {
		return ""
	}
	n := 1
	for n < len(s) && s[n] == s[0] {
		n++
	}
	if n < 3 {
		return ""
	}
	return s[:n]
}

func (m *markdownStream) line() {
	line := m.pending.String()[m.start:]
	m.pending.Reset()
	m.start = 0
	trim := strings.TrimLeft(line, " ")
	run := fenceRun(trim)
	indent := len(line) - len(trim)
	if !m.prose && m.fence == "" && strings.HasPrefix(trim, "|") {
		m.table.WriteString(line)
		m.table.WriteByte('\n')
		return
	}
	m.flushTable()
	switch {
	case m.fence != "":
		if indent <= 3 && strings.HasPrefix(run, m.fence) && strings.TrimSpace(trim[len(run):]) == "" {
			m.closeFence()
			return
		}
		if m.unlabeled {
			m.unlabeledCode.WriteString(line)
			m.unlabeledCode.WriteByte('\n')
			return
		}
		m.writeCode(line)
		return
	case !m.prose && indent <= 3 && run != "":
		m.fence = run
		info := strings.Fields(trim[len(run):])
		m.unlabeled = len(info) == 0
		if !m.unlabeled {
			m.openCode(info[0])
		}
		return
	case m.prose:
		fmt.Fprint(m.out, inlineAfter(line, m.color, m.previous))
	default:
		label := line
		switch {
		case indent <= 3 && strings.HasPrefix(trim, "#"):
			hashes := len(trim) - len(strings.TrimLeft(trim, "#"))
			if hashes <= 6 && len(trim) > hashes && trim[hashes] == ' ' {
				label = inlineMarkdown(strings.TrimSpace(trim[hashes:]), m.color)
				if m.color {
					label = "\x1b[1m" + label + "\x1b[0m"
				}
			} else {
				label = inlineMarkdown(label, m.color)
			}
			fmt.Fprint(m.out, label)
		case indent <= 3 && (trim == "---" || trim == "***" || trim == "___"):
			fmt.Fprint(m.out, strings.Repeat("─", min(m.columns(), 48)))
		case strings.HasPrefix(trim, "- ") || strings.HasPrefix(trim, "* ") || strings.HasPrefix(trim, "+ "):
			fmt.Fprint(m.out, line[:indent], "• ", inlineMarkdown(trim[2:], m.color))
		default:
			fmt.Fprint(m.out, inlineMarkdown(line, m.color))
		}
	}
	fmt.Fprintln(m.out)
	m.previous = 0
	m.partial = false
	m.prose = false
}

func (m *markdownStream) openCode(language string) {
	m.code = syntax.New(language, m.light)
	if language == "" {
		fmt.Fprintln(m.out, "─")
	} else {
		fmt.Fprintln(m.out, "─ "+language+" ─")
	}
}

func (m *markdownStream) writeCode(line string) {
	if m.color {
		line = m.code.Line(line)
	}
	fmt.Fprintln(m.out, line)
}

func (m *markdownStream) closeFence() {
	if m.unlabeled {
		source := m.unlabeledCode.String()
		m.openCode(syntax.Infer(source))
		for source != "" {
			var line string
			line, source, _ = strings.Cut(source, "\n")
			m.writeCode(line)
		}
		m.unlabeledCode.Reset()
		m.unlabeled = false
	}
	m.fence = ""
}

func (m *markdownStream) finish() {
	if m.pending.Len() > m.start {
		m.line()
	} else if m.partial {
		fmt.Fprintln(m.out)
	}
	m.closeFence()
	m.flushTable()
	m.prose, m.partial, m.fence = false, false, ""
	m.previous = 0
}

func inlineMarkdown(s string, color bool) string { return inlineAfter(s, color, 0) }

func inlineAfter(s string, color bool, previous rune) string {
	if !strings.ContainsAny(s, "*_~`[!<\\&") {
		return s
	}
	// Sentinels preserve the original indentation and trailing spaces and
	// keep the parser in inline context when a provider splits a paragraph.
	prefix := "x "
	if unicode.IsLetter(previous) || unicode.IsNumber(previous) {
		prefix = "x"
	}
	src := []byte(prefix + s + " x")
	node := askMarkdown.Parser().Parse(text.NewReader(src))
	return strings.TrimSuffix(strings.TrimPrefix(renderInline(node, src, color), prefix), " x")
}

func renderInline(n ast.Node, src []byte, color bool) string {
	var b strings.Builder
	var visit func(ast.Node, string)
	visit = func(n ast.Node, parent string) {
		style, link := "", ""
		switch v := n.(type) {
		case *ast.Text:
			value := v.Value(src)
			if _, code := n.Parent().(*ast.CodeSpan); !code {
				value = util.ResolveEntityNames(util.ResolveNumericReferences(util.UnescapePunctuations(value)))
			}
			b.WriteString(safeMarkdownText(string(value)))
			return
		case *ast.String:
			b.WriteString(safeMarkdownText(string(v.Value)))
			return
		case *ast.RawHTML:
			b.Write(v.Text(src))
			return
		case *ast.AutoLink:
			b.Write(v.Label(src))
			return
		case *ast.Emphasis:
			style = "\x1b[3m"
			if v.Level == 2 {
				style = "\x1b[1m"
			}
		case *ast.CodeSpan:
			style = "\x1b[36m"
		case *tableast.Strikethrough:
			style = "\x1b[9m"
		case *ast.Link:
			target := string(v.Destination)
			u, err := url.Parse(target)
			if color && err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && strings.IndexFunc(target, unicode.IsControl) < 0 {
				link = "\x1b]8;;" + target + "\x1b\\"
			}
			style = "\x1b[4m"
		}
		if !color {
			style = ""
		}
		b.WriteString(link)
		b.WriteString(style)
		for c := n.FirstChild(); c != nil; c = c.NextSibling() {
			visit(c, parent+style)
		}
		if style != "" {
			b.WriteString("\x1b[0m" + parent)
		}
		if link != "" {
			b.WriteString("\x1b]8;;\x1b\\")
		}
	}
	visit(n, "")
	return b.String()
}
