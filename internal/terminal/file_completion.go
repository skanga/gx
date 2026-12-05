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
)

// Source positions are rune offsets in the editable composer.
type fileQuery struct {
	start, end           int
	prefix, name, parent string
}

func composerFileQuery(text []rune, cursor int, root string) (fileQuery, bool) {
	if len(text) == 0 || text[0] == '/' {
		return fileQuery{}, false
	}
	for i := 0; i < cursor; i++ {
		if text[i] != '@' || i > 0 && !strings.ContainsRune(" \t\r\n([{<'\"`", text[i-1]) {
			continue
		}
		start := i
		quoted := i+1 < len(text) && text[i+1] == '"'
		if quoted {
			i++
		}
		var value strings.Builder
		j := i + 1
		for ; j < cursor; j++ {
			r := text[j]
			if quoted && r == '"' || !quoted && unicode.IsSpace(r) {
				break
			}
			if quoted && r == '\\' {
				j++
				if j >= cursor {
					return fileQuery{}, false
				}
				r = text[j]
			}
			value.WriteRune(r)
		}
		i = j
		if j != cursor {
			continue
		}
		end := cursor
		if quoted {
			for k := cursor; k < len(text); k++ {
				if text[k] == '\\' {
					k++
					continue
				}
				if text[k] == '"' {
					end = k + 1
					break
				}
			}
		}
		path := value.String()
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
	return fileQuery{}, false
}

type fileMatch struct {
	path, disk string
	dir        bool
	score      int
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
type fileResult struct {
	picker  *filePicker
	matches []fileMatch
	status  string
}

func fileNameScore(name, query string) int {
	name, query = strings.ToLower(name), strings.ToLower(query)
	switch {
	case name == query:
		return 4
	case strings.HasPrefix(name, query):
		return 3
	case strings.Contains(name, query):
		return 2
	}
	for _, r := range name {
		next, n := utf8.DecodeRuneInString(query)
		if next == r {
			query = query[n:]
			if query == "" {
				return 1
			}
		}
	}
	return 0
}

func safeFileName(name string) bool {
	return utf8.ValidString(name) && !strings.ContainsFunc(name, func(r rune) bool { return unicode.IsControl(r) || unicode.In(r, unicode.Cf) })
}
func (r *fileResult) add(m fileMatch) {
	pos, _ := slices.BinarySearchFunc(r.matches, m, func(a, b fileMatch) int {
		if a.score != b.score {
			return b.score - a.score
		}
		return strings.Compare(a.path, b.path)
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
	result := fileResult{picker: job.picker, status: "no matching files"}
	info, err := os.Stat(q.parent)
	if err != nil || !info.IsDir() {
		result.status = "Directory unavailable."
		return result
	}
	dir, err := os.Open(q.parent)
	if err != nil {
		result.status = "Directory unavailable."
		return result
	}
	defer dir.Close()
	for job.ctx.Err() == nil {
		entries, err := dir.ReadDir(128)
		for _, entry := range entries {
			name := entry.Name()
			if !safeFileName(name) {
				continue
			}
			score := fileNameScore(name, q.name)
			if score == 0 {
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
			m := fileMatch{path, disk, kind.IsDir(), score}
			result.add(m)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			result.matches = nil
			result.status = "Directory unavailable."
			return result
		}
	}
	if q.name == "" && len(q.prefix) > 1 && !strings.HasSuffix(q.prefix, "//") {
		result.matches = append([]fileMatch{{path: q.prefix, disk: q.parent, dir: true}}, result.matches...)
		result.matches = result.matches[:min(64, len(result.matches))]
	}
	return result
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

func (p *filePicker) rows(width, height int) []string {
	if p == nil || p.dismissed || width < 1 || height < 1 {
		return nil
	}
	var lines []string
	if len(p.matches) == 0 {
		if p.status != "" {
			lines = append(lines, p.status)
		}
	} else {
		count := min(len(p.matches), height, 8)
		start := max(0, p.selected-count+1)
		for i := start; i < start+count; i++ {
			marker := "  "
			if i == p.selected {
				marker = "❯ "
			}
			lines = append(lines, marker+p.matches[i].path)
		}
	}
	for i, line := range lines {
		var row composer
		row.set(line)
		row.cursor = 0
		lines[i], _ = row.viewport(width)
	}
	return lines
}

func mentionText(path string, open bool) string {
	quote := strings.HasSuffix(path, ".") || strings.ContainsFunc(path, func(r rune) bool {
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
	if len(p.matches) == 0 {
		return k == '\t', false
	}
	switch k {
	case up:
		p.selected = (p.selected + len(p.matches) - 1) % len(p.matches)
	case down:
		p.selected = (p.selected + 1) % len(p.matches)
	case '\t', '\r', '\n':
		m := p.matches[p.selected]
		stat := os.Stat
		if p.catalog != nil {
			stat = os.Lstat
		}
		info, err := stat(m.disk)
		if err != nil || info.IsDir() != m.dir || !info.IsDir() && !info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
			c.files = nil
			return true, true
		}
		browse := m.dir && k == '\t'
		replacement := mentionText(m.path, browse)
		if k != '\t' {
			replacement += " "
		}
		q := p.query
		chars := []rune(replacement)
		c.text = slices.Replace(c.text, q.start, q.end, chars...)
		delta := len(chars) - (q.end - q.start)
		c.bound = slices.DeleteFunc(c.bound, func(b boundSkill) bool { return b.start >= q.start && b.start < q.end })
		for i := range c.bound {
			if c.bound[i].start >= q.end {
				c.bound[i].start += delta
			}
		}
		c.cursor = q.start + len(chars)
		c.files = nil
		return true, browse
	default:
		return false, false
	}
	return true, false
}
