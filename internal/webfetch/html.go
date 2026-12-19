package webfetch

import (
	"bytes"
	"strconv"
	"strings"
	"unicode/utf8"
)

const whitespace = " \r\t\n\v\f"

type markdownWriter struct {
	out, title, link                  []byte
	limit, suppress, pre              int
	href                              string
	inTitle, inLink, tableCell, space bool
}

func markdown(input string, limit int) string {
	p := markdownWriter{limit: limit, space: true}
	for len(input) > 0 && len(p.out) < limit {
		before, rest, tag := strings.Cut(input, "<")
		p.text(before)
		if !tag {
			break
		}
		if comment, ok := strings.CutPrefix(rest, "!--"); ok {
			_, input, _ = strings.Cut(comment, "-->")
			continue
		}
		var raw string
		raw, input, tag = strings.Cut(rest, ">")
		if !tag {
			p.text("<" + raw)
			break
		}
		p.tag(raw)
	}
	out := bytes.TrimRight(p.out, whitespace)
	if title := bytes.Trim(p.title, whitespace); len(title) > 0 {
		p.out = nil
		p.inLink = false
		p.write("# ")
		p.write(string(title))
		if len(out) > 0 {
			p.write("\n\n")
			p.write(string(out))
		}
		out = bytes.TrimRight(p.out, whitespace)
	}
	// A byte limit can land inside the last UTF-8 character.
	for len(out) > 0 {
		r, n := utf8.DecodeLastRune(out)
		if r != utf8.RuneError || n != 1 {
			break
		}
		out = out[:len(out)-1]
	}
	if len(out) > 0 && len(out) < limit {
		out = append(out, '\n')
	}
	return string(out)
}

func (p *markdownWriter) write(s string) {
	dst := &p.out
	if p.inLink && p.pre == 0 {
		dst = &p.link
	}
	n := min(len(s), p.limit-len(*dst))
	if n > 0 {
		*dst = append(*dst, s[:n]...)
		p.space = strings.IndexByte(whitespace, s[n-1]) >= 0
	}
}

func (p *markdownWriter) lineBreak(n int) {
	p.out = bytes.TrimRight(p.out, " \t")
	p.space = len(p.out) == 0 || strings.IndexByte(whitespace, p.out[len(p.out)-1]) >= 0
	if len(p.out) == 0 {
		return
	}
	for i := len(p.out) - 1; i >= 0 && p.out[i] == '\n' && n > 0; i-- {
		n--
	}
	p.write(strings.Repeat("\n", n))
}

var entities = map[string]string{
	"amp": "&", "lt": "<", "gt": ">", "quot": "\"", "apos": "'", "nbsp": " ", "copy": "©", "reg": "®", "trade": "™", "mdash": "—", "ndash": "–", "hellip": "…", "lsquo": "‘", "rsquo": "’", "ldquo": "“", "rdquo": "”", "laquo": "«", "raquo": "»", "times": "×", "divide": "÷", "bull": "•", "middot": "·", "sect": "§", "para": "¶", "deg": "°", "plusmn": "±", "euro": "€", "pound": "£", "yen": "¥", "cent": "¢",
}

func entity(raw string) string {
	name := raw[1 : len(raw)-1]
	if s, ok := entities[name]; ok {
		return s
	}
	if num, ok := strings.CutPrefix(name, "#"); ok {
		base := 10
		if strings.HasPrefix(num, "x") || strings.HasPrefix(num, "X") {
			num = num[1:]
			base = 16
		}
		n, err := strconv.ParseUint(num, base, 21)
		if err == nil && n != 0 && utf8.ValidRune(rune(n)) {
			return string(rune(n))
		}
	}
	return raw
}

func (p *markdownWriter) text(raw string) {
	if !p.inTitle && p.suppress > 0 {
		return
	}
	for len(raw) > 0 && len(p.out) < p.limit {
		s := raw[:1]
		decoded := false
		if raw[0] == '&' {
			if end := strings.IndexByte(raw[:min(len(raw), 32)], ';'); end >= 0 {
				s = entity(raw[:end+1])
				raw = raw[end+1:]
				decoded = true
			}
		}
		if !decoded {
			raw = raw[1:]
		}
		if p.inTitle {
			for i := 0; i < len(s) && len(p.title) < p.limit; i++ {
				c := s[i]
				if strings.IndexByte(whitespace, c) >= 0 {
					if len(p.title) == 0 || p.title[len(p.title)-1] == ' ' {
						continue
					}
					c = ' '
				}
				p.title = append(p.title, c)
			}
		} else if !decoded && p.pre == 0 && strings.IndexByte(whitespace, s[0]) >= 0 {
			if !p.space {
				p.write(" ")
			}
		} else {
			p.write(s)
		}
	}
}

func alphaNum(c byte) bool {
	return c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= '0' && c <= '9'
}

func attribute(attrs, want string) (string, bool) {
	for len(attrs) > 0 {
		attrs = strings.TrimLeft(attrs, whitespace)
		if attrs == "" {
			break
		}
		i := 0
		for i < len(attrs) && (alphaNum(attrs[i]) || attrs[i] == '-' || attrs[i] == '_') {
			i++
		}
		if i == 0 {
			attrs = attrs[1:]
			continue
		}
		name := attrs[:i]
		attrs = strings.TrimLeft(attrs[i:], whitespace)
		if !strings.HasPrefix(attrs, "=") {
			continue
		}
		attrs = strings.TrimLeft(attrs[1:], whitespace)
		if attrs == "" {
			break
		}
		var value string
		if q := attrs[0]; q == '"' || q == '\'' {
			value, attrs, _ = strings.Cut(attrs[1:], string(q))
		} else {
			i = strings.IndexAny(attrs, whitespace)
			if i < 0 {
				i = len(attrs)
			}
			value, attrs = attrs[:i], attrs[i:]
		}
		if strings.EqualFold(name, want) {
			p := markdownWriter{limit: len(value) + 16, space: true}
			p.text(value)
			return string(p.out), true
		}
	}
	return "", false
}

func (p *markdownWriter) tag(raw string) {
	tag := strings.Trim(raw, whitespace)
	tag, closing := strings.CutPrefix(tag, "/")
	tag = strings.TrimLeft(tag, whitespace)
	tag, selfClosing := strings.CutSuffix(tag, "/")
	i := 0
	for i < len(tag) && alphaNum(tag[i]) {
		i++
	}
	name := strings.ToLower(tag[:min(i, 32)])
	attrs := tag[i:]
	switch name {
	case "title":
		if closing {
			p.inTitle = false
		} else if !selfClosing && len(p.title) == 0 {
			p.inTitle = true
		}
		return
	case "head", "style", "script", "noscript", "template", "svg", "canvas":
		if closing {
			p.suppress = max(0, p.suppress-1)
		} else if !selfClosing {
			p.suppress++
		}
		return
	}
	if p.suppress > 0 {
		return
	}
	switch name {
	case "h1", "h2", "h3", "h4", "h5", "h6":
		p.lineBreak(2)
		if !closing {
			p.write(strings.Repeat("#", int(name[1]-'0')) + " ")
		}
	case "p", "div", "section", "article", "main", "header", "footer", "blockquote", "ul", "ol":
		p.lineBreak(2)
	case "br":
		p.lineBreak(1)
	case "li":
		p.lineBreak(2)
		if !closing {
			p.write("- ")
		}
	case "a":
		if !closing && !p.inLink {
			p.href, p.inLink = attribute(attrs, "href")
			p.link = p.link[:0]
		} else if closing && p.inLink {
			p.inLink = false
			if text := bytes.Trim(p.link, whitespace); len(text) > 0 {
				p.write("[")
				p.write(string(text))
				p.write("](")
				p.write(p.href)
				p.write(")")
			}
		}
	case "code":
		if p.pre == 0 {
			p.write("`")
		}
	case "pre":
		if closing {
			p.pre = max(0, p.pre-1)
			p.out = bytes.TrimRight(p.out, whitespace)
			p.write("\n```")
			p.lineBreak(2)
		} else {
			p.lineBreak(2)
			p.write("```\n")
			p.pre++
		}
	case "tr":
		if closing {
			if p.tableCell {
				p.write(" ")
				p.tableCell = false
			}
			p.write("|")
		}
		p.lineBreak(2)
	case "td", "th":
		if !closing {
			p.write("| ")
			p.tableCell = true
		} else if p.tableCell {
			p.write(" ")
			p.tableCell = false
		}
	case "img":
		if !closing {
			alt, _ := attribute(attrs, "alt")
			p.text(alt)
		}
	}
}
