package terminal

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"gx/internal/model"
)

type explorationName struct {
	key, text string
}

type explorationRow struct {
	index, calls int
	verb         string
	names        []explorationName
	folders      []string
}

func (g *toolGroup) explore(kind, verb, key, label, folder string) {
	if g.exploration == nil {
		g.exploration = make(map[string]*explorationRow)
	}
	r := g.exploration[kind]
	if r == nil {
		r = &explorationRow{index: len(g.rows), verb: verb}
		g.exploration[kind] = r
		g.rows = append(g.rows, "")
	}
	r.add(kind, key, label, folder)
	g.rows[r.index] = r.text(0)
}

func (r *explorationRow) add(kind, key, label, folder string) {
	r.calls++
	// Move a repeated name to its latest position, keeping the file's original label and link.
	item := explorationName{key, label}
	for i, n := range r.names {
		if n.key == key {
			item = n
			r.names = slices.Delete(r.names, i, i+1)
			break
		}
	}
	r.names = append(r.names, item)
	if kind != "read_file" && len(r.names) == 1 {
		folder = filepath.Clean(folder)
		if i := slices.Index(r.folders, folder); i >= 0 {
			r.folders = slices.Delete(r.folders, i, i+1)
		}
		r.folders = append(r.folders, folder)
	} else {
		r.folders = nil
	}

}

func (r *explorationRow) text(width int) string {
	head := r.verb + " "
	if len(r.names) == 1 {
		row := head + r.names[0].text
		if len(r.folders) > 1 {
			return row + " in " + searchFolderNames(r.folders)
		}
		if r.calls == 1 {
			return row
		}
		if r.verb == "Read" || r.verb == "Reading" {
			return fmt.Sprintf("%s · %d parts", row, r.calls)
		}
		return fmt.Sprintf("%s ×%d", row, r.calls)
	}
	start := len(r.names) - 1
	used := blockWidth(head) + blockWidth(r.names[start].text) + 2
	for start > 0 {
		next := blockWidth(r.names[start-1].text) + 2
		prefix := 0
		if start > 1 {
			prefix = len(fmt.Sprintf("+%d, ", start-1))
		}
		if width > 0 && used+next+prefix > width {
			break
		}
		used += next
		start--
	}
	var b strings.Builder
	b.WriteString(head)
	if start > 0 {
		fmt.Fprintf(&b, "+%d, ", start)
	}
	for i, n := range r.names[start:] {
		if i > 0 {
			b.WriteString(", ")
		}
		b.WriteString(n.text)
	}
	return b.String()
}

func searchFolderNames(folders []string) string {
	parts := strings.Split(filepath.ToSlash(folders[0]), "/")
	common := len(parts)
	for _, f := range folders[1:] {
		next := strings.Split(filepath.ToSlash(f), "/")
		i := 0
		for i < common && i < len(next) && parts[i] == next[i] {
			i++
		}
		common = i
	}
	var names []string
	start := max(0, len(folders)-3)
	if start > 0 {
		names = append(names, fmt.Sprintf("+%d", start))
	}
	for _, f := range folders[start:] {
		p := strings.Split(filepath.ToSlash(f), "/")
		name := strings.Join(p[common:], "/")
		if name == "" {
			name = filepath.Base(f)
		}
		names = append(names, statusLine(name, 100))
	}
	return strings.Join(names, ", ")
}

// Keep just the variable-width portions of the published entry. The next
// tool may update the live group while the transcript viewer is open.
func (g toolGroup) explorationLayout(shown string) func(int) string {
	type span struct {
		start, end int
		row        explorationRow
	}
	var spans []span
	for _, r := range g.exploration {
		if len(r.names) < 2 {
			continue
		}
		pos := 0
		if len(g.rows) > 1 {
			pos = len(g.header(false))
			for _, row := range g.rows[:r.index] {
				pos += len("├ ") + len(row) + 1
			}
		}
		pos += len("● ") // All three row markers have the same UTF-8 length.
		snapshot := *r
		snapshot.names = slices.Clone(r.names)
		spans = append(spans, span{pos, pos + len(g.rows[r.index]), snapshot})
	}
	if len(spans) == 0 {
		return nil
	}
	slices.SortFunc(spans, func(a, b span) int { return a.start - b.start })
	return func(width int) string {
		var b strings.Builder
		offset := 0
		for _, s := range spans {
			b.WriteString(shown[offset:s.start])
			b.WriteString(s.row.text(width))
			offset = s.end
		}
		b.WriteString(shown[offset:])
		return b.String()
	}
}

// Preview against independent slices because a repeated name moves to the end.
// Width-dependent rendering also reads the row from the exploration map.
func (t *Terminal) previewExploration(kind, target, path, pattern string) {
	prior := t.group.exploration[kind]
	row := *prior
	row.names = slices.Clone(prior.names)
	row.folders = slices.Clone(prior.folders)
	key, label := pattern, pattern
	switch kind {
	case "read_file":
		row.verb = "Reading"
		key = target
		if key == "" && path != "" {
			key = filepath.Clean(path)
		}
		label = filepath.Base(key)
	case "glob_files":
		row.verb = "Matching"
	default:
		row.verb = "Searching"
	}
	if key != "" {
		row.add(kind, key, model.SafeCallText(label, 100), path)
	}
	t.group.exploration[kind] = &row
	t.previewRow(row.index, row.text(0))
	t.group.exploration[kind] = prior
}
