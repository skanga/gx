package workspace

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"unicode/utf8"

	"gx/internal/safepath"
)

const grepCollectionLimit = 2000
const grepLineLimit = 2000

type grepResults struct {
	lines, files int
	capped       bool
	rows         []string
}

func asciiLower(s string) string {
	if strings.IndexAny(s, "ABCDEFGHIJKLMNOPQRSTUVWXYZ") < 0 {
		return s
	}
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

// Keep only the display prefix and enough trailing bytes to match across reads.
func grepLine(ctx context.Context, r *bufio.Reader, needle string, fold bool) (line string, matched, valid bool, err error) {
	var prefix []byte
	var tail, carry string
	length := 0
	for {
		if ctx.Err() != nil {
			return "", false, false, ctx.Err()
		}
		chunk, err := r.ReadSlice('\n')
		if err != nil && err != bufio.ErrBufferFull && err != io.EOF {
			return "", false, false, err
		}
		if len(chunk) == 0 && length == 0 && err == io.EOF {
			return "", false, false, io.EOF
		}
		chunk = bytes.TrimSuffix(chunk, []byte{'\n'})
		length += len(chunk)
		prefix = append(prefix, chunk[:min(len(chunk), grepLineLimit-len(prefix))]...)
		piece := carry + string(chunk)
		carry = ""
		if err == bufio.ErrBufferFull {
			// A multibyte rune can straddle the reader's buffer.
			start := len(piece)
			for start > 0 && len(piece)-start < utf8.UTFMax && !utf8.RuneStart(piece[start-1]) {
				start--
			}
			if start > 0 && !utf8.FullRuneInString(piece[start-1:]) {
				carry = piece[start-1:]
				piece = piece[:start-1]
			}
		}
		if !utf8.ValidString(piece) || strings.IndexByte(piece, 0) >= 0 {
			return "", false, false, nil
		}
		if !matched {
			if fold {
				piece = asciiLower(piece)
			}
			window := tail + piece
			matched = strings.Contains(window, needle)
			if !matched {
				tail = window[max(0, len(window)-len(needle)+1):]
			}
		}
		if err != bufio.ErrBufferFull {
			break
		}
	}
	if length > grepLineLimit {
		for len(prefix) > 0 && !utf8.Valid(prefix) {
			prefix = prefix[:len(prefix)-1]
		}
		return findSafe(string(prefix), true) + "...", matched, true, nil
	}
	return findSafe(strings.TrimSuffix(string(prefix), "\r"), true), matched, true, nil
}

type grepHit struct {
	number int
	before []string
	text   string
	after  []string
}

func (g *grepResults) scan(ctx context.Context, p *findInput, path, name string, private privateFile) error {
	f, err := safepath.Open(path, false)
	if errors.Is(err, os.ErrPermission) {
		return err
	}
	if err != nil {
		return nil
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil || private.matches(path, st) {
		return nil
	}
	contextLines := p.Context
	if st.Size() > 200*1024 {
		contextLines = 0
	}
	needle := *p.Pattern
	if p.IgnoreCase {
		needle = asciiLower(needle)
	}
	r := bufio.NewReaderSize(f, int(min(st.Size()+1, 64*1024)))
	var hits []grepHit
	var prior []string
	lines := 0
	for n := 1; ; n++ {
		line, matched, valid, err := grepLine(ctx, r, needle, p.IgnoreCase)
		if err == io.EOF {
			break
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if err != nil || !valid {
			return nil
		}
		for i := len(hits) - 1; i >= 0 && n-hits[i].number <= contextLines; i-- {
			hits[i].after = append(hits[i].after, line)
		}
		if g.capped {
			if len(hits) == 0 || n-hits[len(hits)-1].number >= contextLines {
				break
			}
			continue
		}
		if matched {
			index := g.lines + lines
			if p.Mode == "matches" && index >= p.Offset && index-p.Offset < p.Limit {
				hits = append(hits, grepHit{number: n, before: append([]string(nil), prior...), text: line})
			}
			lines++
			if p.Mode != "count" && index+1 >= grepCollectionLimit {
				g.capped = true
				if contextLines == 0 || len(hits) == 0 {
					break
				}
			}
		}
		if contextLines > 0 {
			prior = append(prior, line)
			if len(prior) > contextLines {
				prior = prior[1:]
			}
		}
	}
	if lines == 0 {
		return nil
	}
	g.lines += lines
	if p.Mode == "files_with_matches" && g.files >= p.Offset && g.files-p.Offset < p.Limit {
		g.rows = append(g.rows, " - "+name+"\n")
	}
	g.files++
	for _, hit := range hits {
		var b strings.Builder
		for i, s := range hit.before {
			fmt.Fprintf(&b, "   %s:%d- %s\n", name, hit.number-len(hit.before)+i, s)
		}
		fmt.Fprintf(&b, " - %s:%d: %s\n", name, hit.number, hit.text)
		for i, s := range hit.after {
			fmt.Fprintf(&b, "   %s:%d- %s\n", name, hit.number+i+1, s)
		}
		g.rows = append(g.rows, b.String())
	}
	return nil
}

func (g *grepResults) write(b *strings.Builder, p *findInput, pattern string) {
	if p.Mode == "count" {
		fmt.Fprintf(b, "[grep] count %d matching lines in %d files for %s\n", g.lines, g.files, pattern)
		return
	}
	total, unit, noun := g.lines, "matches", "matches"
	if p.Mode == "files_with_matches" {
		total, unit, noun = g.files, "files with matches", "files"
	}
	end := min(total, p.Offset) + len(g.rows)
	switch {
	case total == 0:
		fmt.Fprintf(b, "[grep] no %s for %s\n", unit, pattern)
	case len(g.rows) == 0:
		fmt.Fprintf(b, "[grep] no %s for %s at offset %d (%d total %s)\n", unit, pattern, p.Offset, total, noun)
	case p.Offset == 0 && end == total:
		fmt.Fprintf(b, "[grep] %d %s for %s\n", end, unit, pattern)
	default:
		fmt.Fprintf(b, "[grep] %d %s for %s (showing %d-%d of %d)\n", len(g.rows), unit, pattern, p.Offset+1, end, total)
	}
	for _, s := range g.rows {
		b.WriteString(s)
	}
	if end < total {
		fmt.Fprintf(b, "... more %s available; use offset %d to continue\n", noun, end)
	}
	if g.capped {
		fmt.Fprintf(b, "... match collection cap reached at %d matches before all candidate files were scanned\n", grepCollectionLimit)
	}
}
