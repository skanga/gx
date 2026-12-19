package terminal

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/rivo/uniseg"

	"gx/internal/filetree"
	"gx/internal/syntax"
	"gx/internal/workspace"
)

// Source positions are rune offsets in the editable composer.
type fileQuery struct {
	start, end           int
	prefix, name, parent string
}

// A few commands own their argument picker or accept literal package names.
func commandOwnsFileQuery(text []rune) bool {
	for len(text) > 0 && strings.ContainsRune(" \t\r\n", text[0]) {
		text = text[1:]
	}
	if len(text) == 0 || text[0] != '/' {
		return false
	}
	for i, r := range text {
		if r != ' ' && r != '\t' {
			continue
		}
		switch string(text[:i]) {
		case "/mcp", "/hook", "/hooks":
			return true
		case "/copy", "/model", "/effort", "/provider", "/login":
			return r == ' '
		}
		break
	}
	return false
}

func composerFileQuery(text []rune, cursor int, root string) (fileQuery, bool) {
	if cursor < 0 || cursor > len(text) || commandOwnsFileQuery(text) {
		return fileQuery{}, false
	}
	if !slices.Contains(text[:cursor], '@') {
		return fileQuery{}, false
	}
	draft := string(text)
	path, first, last, ok := workspace.FileMentionQuery(draft, len(string(text[:cursor])))
	if !ok {
		return fileQuery{}, false
	}
	start := utf8.RuneCountInString(draft[:first])
	end := start + utf8.RuneCountInString(draft[first:last])
	if path == "." || path == ".." || path == "~" {
		path += "/"
	}
	split := strings.LastIndexByte(path, '/') + 1
	if split == 0 {
		return fileQuery{start: start, end: end, name: path, parent: root}, true
	}
	prefix := path[:split]
	dir := filepath.FromSlash(prefix)
	if strings.HasPrefix(prefix, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return fileQuery{}, false
		}
		dir = filepath.Join(home, filepath.FromSlash(prefix[2:]))
	} else if !filepath.IsAbs(dir) {
		dir = filepath.Join(root, dir)
	}
	return fileQuery{start, end, prefix, path[split:], dir}, true
}

type fileMatch struct {
	path, disk string
	dir        bool
	score      fileScore
	spans      []highlightSpan
}
type filePicker struct {
	catalog   *fileCatalog
	query     fileQuery
	matches   []fileMatch
	selected  int
	status    string
	dismissed bool
}
type fileJob struct {
	ctx    context.Context
	picker *filePicker
}

const filesUnavailable = "Files unavailable. tab to retry; esc to dismiss."
const directoryUnavailable = "Directory unavailable. tab to retry; esc to dismiss."
const selectionUnavailable = "Selection unavailable. navigate to choose; tab to retry."
const noMatchingFiles = "no matching files"

type fileResult struct {
	picker  *filePicker
	matches []fileMatch
	status  string
}

func (r *fileResult) add(m fileMatch) {
	pos, _ := slices.BinarySearchFunc(r.matches, m, func(a, b fileMatch) int {
		if order := a.score.compare(b.score); order != 0 {
			return order
		}
		left, right := strings.TrimSuffix(a.path, "/"), strings.TrimSuffix(b.path, "/")
		if r.picker.query.name != "" && len(left) != len(right) {
			return len(left) - len(right)
		}
		return strings.Compare(left, right)
	})
	if pos < 64 {
		r.matches = slices.Insert(r.matches, pos, m)
		if len(r.matches) > 64 {
			r.matches = r.matches[:64]
		}
	}
}
func listFileMatches(job fileJob) fileResult {
	if job.picker.catalog != nil {
		return job.picker.catalog.search(job)
	}
	q := job.picker.query
	result := fileResult{picker: job.picker, status: noMatchingFiles}
	info, err := os.Stat(q.parent)
	if err != nil || !info.IsDir() {
		result.status = directoryUnavailable
		return result
	}
	dir, err := os.Open(q.parent)
	if err != nil {
		result.status = directoryUnavailable
		return result
	}
	defer dir.Close()
	matcher := newFileMatcher(q.name)
	for job.ctx.Err() == nil {
		entries, err := dir.ReadDir(128)
		for _, entry := range entries {
			name := entry.Name()
			if !filetree.SafeName(name) {
				continue
			}
			score, _, matched := matcher.score(name, false)
			if !matched {
				continue
			}
			disk := filepath.Join(q.parent, name)
			kind := entry.Type()
			if kind&os.ModeSymlink != 0 {
				info, e := os.Stat(disk)
				if e != nil {
					continue
				}
				kind = info.Mode()
			}
			if !kind.IsRegular() && !kind.IsDir() {
				continue
			}
			path := q.prefix + name
			if kind.IsDir() {
				path += "/"
			}
			m := fileMatch{path: path, disk: disk, dir: kind.IsDir(), score: score}
			result.add(m)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			result.matches = nil
			result.status = directoryUnavailable
			return result
		}
	}
	if q.name == "" && len(q.prefix) > 1 && !strings.HasSuffix(q.prefix, "//") {
		result.matches = append([]fileMatch{{path: q.prefix, disk: q.parent, dir: true}}, result.matches...)
		result.matches = result.matches[:min(64, len(result.matches))]
	}
	result.highlight(matcher, len(q.prefix))
	return result
}

func (r *fileResult) highlight(matcher *fileMatcher, prefix int) {
	if len(matcher.query) == 0 {
		return
	}
	for i := range r.matches {
		match := &r.matches[i]
		_, spans, _ := matcher.score(strings.TrimSuffix(match.path[prefix:], "/"), true)
		for j := range spans {
			spans[j].start += prefix
			spans[j].end += prefix
		}
		match.spans = spans
	}
}

// At most one filesystem scan runs at a time. The input loop can supersede a
// waiting job and ignores replies belonging to an older composer selection.
func fileWorker(stop <-chan struct{}, jobs <-chan fileJob, replies chan<- fileResult) {
	for {
		select {
		case <-stop:
			return
		case job := <-jobs:
			result := listFileMatches(job)
			select {
			case <-stop:
				return
			case <-job.ctx.Done():
			case replies <- result:
			}
		}
	}
}

func (p *filePicker) unavailable() bool {
	return p.status == directoryUnavailable || p.status == filesUnavailable
}

func (p *filePicker) rows(width, height int, palette syntax.Palette) []string {
	if p == nil || p.dismissed || width < 1 || height < 1 {
		return nil
	}
	var lines []string
	if p.selected < 0 && !p.unavailable() {
		lines = append(lines, selectionUnavailable)
	} else if len(p.matches) == 0 && p.status != "" {
		lines = append(lines, p.status)
	}
	headers := len(lines)
	count := min(len(p.matches), height-headers, 8)
	start := max(0, p.selected-count+1)
	for i := start; i < start+count; i++ {
		marker := "  "
		if i == p.selected {
			marker = "❯ "
		}
		lines = append(lines, marker+p.matches[i].path)
	}
	for i, line := range lines {
		visible := line
		graphemes := uniseg.NewGraphemes(line)
		used := 0
		for graphemes.Next() {
			used += graphemes.Width()
			if used > width {
				end, _ := graphemes.Positions()
				visible = line[:end]
				break
			}
		}
		if i >= headers {
			index := start + i - headers
			match := p.matches[index]
			slot := "dim"
			if index == p.selected {
				slot = pickerFill
			}
			open, close := palette.Style(slot, "", "")
			markerBytes := len(line) - len(match.path)
			if len(visible) > markerBytes {
				visible = visible[:markerBytes] + highlightPath(visible[markerBytes:], match.spans, open)
			}
			visible = open + visible + close
		}
		lines[i] = visible
	}
	return lines
}

func mentionText(path string, open, quoted bool) string {
	quote := quoted || strings.HasSuffix(path, ".") || open && strings.HasSuffix(path, "./") || strings.ContainsFunc(path, func(r rune) bool {
		return r < 128 && !unicode.IsLetter(r) && !unicode.IsDigit(r) && !strings.ContainsRune("_-./~", r)
	})
	if !quote {
		return "@" + path
	}
	value := "@\"" + strings.NewReplacer("\\", "\\\\", "\"", "\\\"").Replace(path)
	if !open {
		value += "\""
	}
	return value
}

// A folder selected with Tab stays open for browsing. Enter commits a mention
// and separates it from the next word. Neither action reads the file contents.
func (c *composer) fileKey(k key) (handled, refresh bool) {
	p := c.files
	if p == nil || p.dismissed {
		return false, false
	}
	if k == 27 {
		p.dismissed = true
		return true, false
	}
	if (p.selected < 0 || p.unavailable()) && k == '\t' {
		return true, true
	}
	if len(p.matches) == 0 || p.selected < 0 {
		switch k {
		case '\r', '\n':
			return p.selected < 0 || p.status != noMatchingFiles, false
		case '\t':
			return true, false
		case up, down, selectUp, selectDown, pageUp, pageDown, selectPageUp, selectPageDown:
			if len(p.matches) > 0 {
				p.selected = 0
				if verticalDelta(k, c.pageRows) < 0 {
					p.selected = len(p.matches) - 1
				}
				return true, false
			}
		}
		return false, false
	}
	switch k {
	case up, down, selectUp, selectDown, pageUp, pageDown, selectPageUp, selectPageDown:
		delta := verticalDelta(k, c.pageRows)
		p.selected = wrapSelection(p.selected, delta, len(p.matches))
	case '\t', '\r', '\n':
		m := p.matches[p.selected]
		stat := os.Stat
		if p.catalog != nil {
			stat = os.Lstat
		}
		info, err := stat(m.disk)
		if err != nil || info.IsDir() != m.dir || !info.IsDir() && !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
			p.selected = -1
			return true, false
		}
		browse := m.dir && k == '\t'
		q := p.query
		path := m.path
		if p.catalog != nil && strings.HasPrefix(path, "~") {
			path = "./" + path
		}
		quoted := q.start+1 < len(c.text) && c.text[q.start+1] == '"'
		replacement := mentionText(path, browse, quoted)
		reuseSpace := !browse && q.end < len(c.text) && strings.ContainsRune(" \t\r\n", c.text[q.end])
		if !browse && !reuseSpace {
			replacement += " "
		}
		chars := []rune(replacement)
		cursor := q.start + len(chars)
		if reuseSpace {
			cursor++
		}
		c.replaceText(q.start, q.end, chars, cursor)
		c.autoSpaceCursor = 0
		if !reuseSpace && !browse {
			c.autoSpaceCursor = cursor
		}
		c.files = nil
		return true, browse
	default:
		return false, false
	}
	return true, false
}
