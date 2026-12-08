package workspace

import (
	"fmt"
	"path"
	"strings"
	"unicode/utf8"
)

// Keep the start and the most recent end of each undelivered output delta.
// The tail is circular so many short writes after overflow stay inexpensive.
type shellOutput struct {
	limit      int
	head, tail []byte
	next       int
	total      int64
}

func (o *shellOutput) Write(p []byte) (int, error) {
	n := len(p)
	o.total += int64(n)
	half := o.capacity() / 2
	h := min(len(p), half-len(o.head))
	o.head = append(o.head, p[:h]...)
	p = p[h:]
	if len(p) >= half {
		o.tail = append(o.tail[:0], p[len(p)-half:]...)
		o.next = 0
		return n, nil
	}
	fill := min(len(p), half-len(o.tail))
	o.tail = append(o.tail, p[:fill]...)
	p = p[fill:]
	if len(p) > 0 {
		end := copy(o.tail[o.next:], p)
		copy(o.tail, p[end:])
		o.next = (o.next + len(p)) % half
	}
	return n, nil
}

func (o *shellOutput) capacity() int {
	if o.limit == 0 {
		return outputLimit
	}
	return o.limit
}

func (o *shellOutput) text() string {
	tail := string(o.tail[o.next:]) + string(o.tail[:o.next])
	if o.total <= int64(o.capacity()) {
		return string(o.head) + tail
	}
	head := o.head
	// Boundaries in the captured byte stream can split a multibyte rune.
	for len(head) > 0 {
		r, n := utf8.DecodeLastRune(head)
		if r != utf8.RuneError || n != 1 {
			break
		}
		head = head[:len(head)-1]
	}
	for len(tail) > 0 && !utf8.RuneStart(tail[0]) {
		tail = tail[1:]
	}
	return fmt.Sprintf("%s\n[... %d bytes omitted ...]\n%s", head, o.total-int64(len(head)+len(tail)), tail)
}

const (
	lineParseAdvice = "The shell could not parse the command. Earlier lines may have run. Check their effects and correct the quoting or syntax before submitting the command again."
	zshParseAdvice  = "The shell reported a parse error. Correct the quoting or syntax before submitting the command again."
	usageAdvice     = "The command reported a usage error. Check its required arguments and submit a corrected command."
)

// Match fx's shell diagnostics. Compiler errors and ordinary test failures
// must retain their own explanation without a shell-syntax diagnosis.
func shellFailureAdvice(code int, output string, whole bool) string {
	if code <= 0 {
		return ""
	}
	usage := false
	nonempty := 0
	for _, line := range strings.Split(output, "\n") {
		line = strings.Trim(line, " \t\r")
		if line == "" {
			continue
		}
		nonempty++
		lower := strings.ToLower(line)
		if nonempty <= 4 && strings.HasPrefix(lower, "usage:") {
			usage = true
		}
		token, msg, ok := strings.Cut(line, ":")
		if !ok || strings.Contains(token, " ") || strings.Contains(lower, "condition expected") {
			continue
		}
		parse := false
		for _, signature := range []string{"unmatched", "unexpected eof while looking for matching", "syntax error", "parse error", "unterminated quoted string"} {
			if strings.Contains(lower, signature) {
				parse = true
				break
			}
		}
		if !parse {
			continue
		}
		base := path.Base(token)
		switch {
		case base == "sh" || base == "bash" || base == "dash", token == "/dev/fd/0" && strings.HasPrefix(msg, " eval:"):
			return lineParseAdvice
		case base == "zsh" || token == "(eval)":
			if whole && strings.Trim(output, " \t\r\n") == line {
				return zshParseAdvice
			}
		}
	}
	if usage {
		return usageAdvice
	}
	return ""
}

// If the delta contains invalid UTF-8 or a NUL, present unsafe bytes as
// visible hex escapes. Replay offsets continue to address the raw stream.
func shellDisplay(text string) (string, bool) {
	if utf8.ValidString(text) && strings.IndexByte(text, 0) < 0 {
		return text, false
	}
	const hex = "0123456789abcdef"
	var b strings.Builder
	for len(text) > 0 {
		r, n := utf8.DecodeRuneInString(text)
		if (r == utf8.RuneError && n == 1) || (r < ' ' && r != '\n' && r != '\t') || r == 0x7f {
			c := text[0]
			b.WriteString(`\x`)
			b.WriteByte(hex[c>>4])
			b.WriteByte(hex[c&15])
		} else {
			b.WriteString(text[:n])
		}
		text = text[n:]
	}
	return b.String(), true
}
