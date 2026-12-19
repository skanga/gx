package terminal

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
type MarkdownStream struct {
	out           io.Writer
	color         bool
	width         func() int
	pending       strings.Builder
	start         int
	previous      rune
	fence         string
	fenceIndent   int
	closedFence   bool
	quote         string
	ordered       []orderedIndent
	code          syntax.Painter
	unlabeled     bool
	unlabeledCode strings.Builder
	palette       syntax.Palette
	table         strings.Builder
	prose         bool
	partial       bool
}

func NewMarkdownStream(out io.Writer, color bool, palette syntax.Palette, width func() int) *MarkdownStream {
	return &MarkdownStream{out: out, color: color, palette: palette, width: width}
}

func (m *MarkdownStream) columns() int {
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

func (m *MarkdownStream) Push(chunk string) {
	chunk = safeMarkdownText(chunk)
	for chunk != "" {
		head, tail, ended := strings.Cut(chunk, "\n")
		m.pending.WriteString(head)
		if ended {
			m.line(true)
			chunk = tail
		} else {
			m.preview()
			break
		}
	}
}

func (m *MarkdownStream) preview() {
	rest := m.pending.String()[m.start:]
	if rest == "" || m.fence != "" {
		return
	}
	if !m.prose {
		if m.quote != "" || len(m.ordered) > 0 || mayStartMarkdownBlock(rest) {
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
	plain := m.inlineAfter(src, false, m.previous)
	if strings.ContainsAny(plain, "*_~`[!<\\&") {
		return
	}
	fmt.Fprint(m.out, m.inlineAfter(src, m.color, m.previous))
	m.consume(src)
}

func (m *MarkdownStream) consume(src string) {
	m.partial = true
	m.previous, _ = utf8.DecodeLastRuneInString(src)
	m.start += len(src)
	if m.start == m.pending.Len() {
		m.pending.Reset()
		m.start = 0
	}
}

func mayStartMarkdownBlock(s string) bool {
	if possibleOrdered.MatchString(s) || strings.HasPrefix(s, "•") || thematicRule(s) {
		return true
	}
	switch s[0] {
	case ' ', '\t', '#', '|', '>':
		return true
	case '+', '-', '*':
		return len(s) == 1 || s[1] == ' ' || s[1] == '\t' || strings.Trim(s, s[:1]+" \t") == ""
	case '_', '~', '`':
		return strings.Trim(s, s[:1]+" \t") == "" || fenceRun(s) != ""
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

// A stream may stop immediately after a closing fence, before its newline.
func (m *MarkdownStream) hasCompletedFence() bool {
	if m.closedFence || m.fence == "" {
		return m.closedFence
	}
	line := strings.TrimLeft(m.pending.String()[m.start:], " \t")
	return m.closesFence(line, fenceRun(line))
}

func (m *MarkdownStream) closesFence(line, run string) bool {
	return strings.HasPrefix(run, m.fence) && strings.TrimSpace(line[len(run):]) == ""
}

func (m *MarkdownStream) line(hasNewline bool) {
	line := m.pending.String()[m.start:]
	m.pending.Reset()
	m.start = 0
	trim := strings.TrimLeft(line, " \t")
	run := fenceRun(trim)
	indent := len(line) - len(trim)
	if !m.prose && m.fence == "" && strings.HasPrefix(trim, "|") {
		m.quote = ""
		m.listShift(line)
		m.table.WriteString(line)
		m.table.WriteByte('\n')
		return
	}
	m.flushTable()
	switch {
	case m.fence != "":
		if m.closesFence(trim, run) {
			m.closedFence = true
			m.closeFence()
			return
		}
		line = line[min(indent, m.fenceIndent):]
		if m.unlabeled {
			m.unlabeledCode.WriteString(line)
			m.unlabeledCode.WriteByte('\n')
			return
		}
		m.writeCode(line)
		return
	case !m.prose && run != "":
		m.quote = ""
		m.listShift(line)
		m.fenceIndent = indent
		m.fence = run
		info := strings.Fields(trim[len(run):])
		m.unlabeled = len(info) == 0
		if !m.unlabeled {
			m.openCode(info[0])
		}
		return
	}
	if hasNewline && (len(line)-len(strings.TrimRight(line, "\\")))%2 == 1 {
		line = line[:len(line)-1]
	}
	if m.prose {
		fmt.Fprint(m.out, m.inlineAfter(line, m.color, m.previous))
	} else {
		m.blockLine(line)
	}
	fmt.Fprintln(m.out)
	m.previous = 0
	m.partial = false
	m.prose = false
}

func (m *MarkdownStream) openCode(language string) {
	m.code = m.palette.Painter(language)
	if language == "" {
		fmt.Fprintln(m.out, "─")
	} else {
		fmt.Fprintln(m.out, "─ "+language+" ─")
	}
}

func (m *MarkdownStream) writeCode(line string) {
	if m.color {
		line = m.code.Line(line)
	}
	fmt.Fprintln(m.out, line)
}

func (m *MarkdownStream) closeFence() {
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

func (m *MarkdownStream) Finish() {
	if m.pending.Len() > m.start {
		m.line(false)
	} else if m.partial {
		fmt.Fprintln(m.out)
	}
	m.closeFence()
	m.flushTable()
	m.prose, m.partial, m.fence = false, false, ""
	m.closedFence = false
	m.quote = ""
	m.ordered = nil
	m.previous = 0
}

func (m *MarkdownStream) inlineMarkdown(s string) string { return m.inlineAfter(s, m.color, 0) }

func (m *MarkdownStream) inlineAfter(s string, color bool, previous rune) string {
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
	return strings.TrimSuffix(strings.TrimPrefix(m.renderInline(node, src, color), prefix), " x")
}

func (m *MarkdownStream) renderInline(n ast.Node, src []byte, color bool) string {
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
			style, _ = m.palette.Style("inline_code", "\x1b[36m", "")
		case *tableast.Strikethrough:
			style = "\x1b[9m"
		case *ast.Link:
			target := string(v.Destination)
			u, err := url.Parse(target)
			if color && err == nil && (u.Scheme == "http" || u.Scheme == "https") && u.Host != "" && strings.IndexFunc(target, unicode.IsControl) < 0 {
				link = "\x1b]8;;" + target + "\x1b\\"
			}
			style, _ = m.palette.Style("link", "\x1b[4m", "")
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
