package terminal

import (
	"cmp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/rivo/uniseg"
)

// The picker compares exact matches, placements reaching the filename, then
// alignment quality and earliest start. Remaining ties use path length and bytes.
type fileScore struct {
	tier, quality, first int
}

func (s fileScore) compare(other fileScore) int {
	return cmp.Or(cmp.Compare(other.tier, s.tier), cmp.Compare(other.quality, s.quality), cmp.Compare(s.first, other.first))
}

func foldedLetter(r rune) rune {
	if r >= 'a' && r <= 'z' {
		return r - 'a' + 'A'
	}
	if r < utf8.RuneSelf {
		return r
	}
	least := r
	for next := unicode.SimpleFold(r); next != r; next = unicode.SimpleFold(next) {
		least = min(least, next)
	}
	return least
}

func pathClass(r rune) byte {
	switch {
	case r == '/':
		return '/'
	case r >= 'a' && r <= 'z':
		return 'a'
	case r >= 'A' && r <= 'Z':
		return 'A'
	case r >= '0' && r <= '9':
		return '0'
	case r >= 128:
		return 'L'
	case r == ' ' || r == '\t' || r == '\n' || r == '\r':
		return ' '
	default:
		return '-'
	}
}

func pathBonus(prev, current byte) int {
	switch current {
	case ' ', '/', '-':
		return 8
	}
	switch prev {
	case '/':
		return 9
	case ' ', '-':
		return 8
	}
	if prev == 'a' && current == 'A' || prev != '0' && current == '0' {
		return 7
	}
	return 0
}

type fileLetter struct {
	fold          rune
	bonus, offset int
}
type alignState struct {
	quality, start, parent int
	valid                  bool
}

func (s *alignState) improve(candidate alignState) {
	if candidate.valid && (!s.valid || candidate.quality > s.quality || candidate.quality == s.quality && candidate.start < s.start) {
		*s = candidate
	}
}

type alignCell struct {
	pos    int
	states [4]alignState
}

// Scratch storage belongs to one search and is reused for every path.
type fileMatcher struct {
	query                        []rune
	letters                      []fileLetter
	forward, backward, positions []int
	cells                        []alignCell
}

func newFileMatcher(query string) *fileMatcher {
	q := []rune(query)
	for i, r := range q {
		q[i] = foldedLetter(r)
	}
	return &fileMatcher{query: q, forward: make([]int, len(q)), backward: make([]int, len(q)), positions: make([]int, len(q))}
}

func runSlot(bonus int) int {
	switch bonus {
	case 7:
		return 1
	case 8:
		return 2
	case 9:
		return 3
	}
	return 0
}

var runBonuses = [4]int{4, 7, 8, 9}

func consecutiveRun(run, bonus int) int {
	if bonus >= 8 && bonus > run {
		return bonus
	}
	return run
}

func (m *fileMatcher) greedyScore(start int) fileScore {
	first := m.forward[0]
	run := m.letters[first].bonus
	quality := 16 + 2*run
	for i := 1; i < len(m.query); i++ {
		pos := m.forward[i]
		gap := pos - m.forward[i-1] - 1
		bonus := m.letters[pos].bonus
		if gap == 0 {
			run = consecutiveRun(run, bonus)
			quality += 16 + max(4, run, bonus)
		} else {
			quality += 16 + bonus - gap - 2
			run = bonus
		}
	}
	copy(m.positions, m.forward)
	return fileScore{quality: quality, first: first - start}
}

// Find the highest-scoring subsequence. A row holds the possible positions
// of one query letter. For gaps, a running maximum covers all earlier cells.
// For adjacent letters, the predecessor's run bonus affects the next score.
func (m *fileMatcher) align(start, endMin int) (fileScore, bool) {
	n := len(m.letters)
	j := start
	for i, r := range m.query {
		if i == len(m.query)-1 {
			j = max(j, endMin)
		}
		for j < n && m.letters[j].fold != r {
			j++
		}
		if j == n {
			return fileScore{}, false
		}
		m.forward[i] = j
		j++
	}
	j = n - 1
	budget := 0
	for i := len(m.query) - 1; i >= 0; i-- {
		for m.letters[j].fold != m.query[i] {
			j--
		}
		m.backward[i] = j
		budget += j - m.forward[i] + 1
		j--
	}
	if budget == len(m.query) || budget > 4096 {
		return m.greedyScore(start), true
	}
	m.cells = m.cells[:0]
	prevBegin, prevEnd := 0, 0
	for row, r := range m.query {
		gapIndex := prevBegin
		var bestGap alignState
		for pos := m.forward[row]; pos <= m.backward[row]; pos++ {
			if m.letters[pos].fold != r {
				continue
			}
			cell := alignCell{pos: pos}
			bonus := m.letters[pos].bonus
			slot := runSlot(bonus)
			if row == 0 {
				cell.states[slot] = alignState{16 + 2*bonus, pos, -1, true}
			} else {
				for gapIndex < prevEnd && m.cells[gapIndex].pos < pos-1 {
					prior := &m.cells[gapIndex]
					for k, s := range prior.states {
						s.quality += prior.pos
						s.parent = gapIndex*4 + k
						bestGap.improve(s)
					}
					gapIndex++
				}
				if gapIndex < prevEnd && m.cells[gapIndex].pos == pos-1 {
					for k, s := range m.cells[gapIndex].states {
						run := consecutiveRun(runBonuses[k], bonus)
						s.quality += 16 + max(run, bonus)
						s.parent = gapIndex*4 + k
						cell.states[runSlot(run)].improve(s)
					}
				}
				gap := bestGap
				gap.quality += 16 + bonus - pos - 1
				cell.states[slot].improve(gap)
			}
			m.cells = append(m.cells, cell)
		}
		prevBegin, prevEnd = prevEnd, len(m.cells)
	}
	var best alignState
	for i := prevBegin; i < prevEnd; i++ {
		for k, s := range m.cells[i].states {
			s.parent = i*4 + k
			best.improve(s)
		}
	}
	link := best.parent
	for i := len(m.positions) - 1; i >= 0; i-- {
		cell := &m.cells[link/4]
		m.positions[i] = cell.pos
		link = cell.states[link%4].parent
	}
	return fileScore{quality: best.quality, first: best.start - start}, true
}

type highlightSpan struct{ start, end int }

func (m *fileMatcher) score(path string, highlight bool) (fileScore, []highlightSpan, bool) {
	if len(m.query) == 0 {
		return fileScore{}, nil, true
	}
	if len(m.query) > len(path) || len(path) > 2048 {
		return fileScore{}, nil, false
	}
	m.letters = m.letters[:0]
	prev := byte('/')
	base, parent := 0, 0
	for offset, r := range path {
		class := pathClass(r)
		m.letters = append(m.letters, fileLetter{foldedLetter(r), pathBonus(prev, class), offset})
		if r == '/' {
			parent, base = base, len(m.letters)
		}
		prev = class
	}
	best, inside := m.align(base, base)
	from, last := base, base
	if inside {
		best.tier = 1
		best.quality += 4
	}
	if base > 0 && len(m.query) > 1 && (!inside || best.quality < 25*len(m.query)+9) {
		if crossing, ok := m.align(parent, base); ok && (!inside || crossing.quality > best.quality) {
			best = crossing
			best.tier = 1
			from, last = parent, base
		}
	}
	if best.tier == 0 {
		var ok bool
		if best, ok = m.align(0, 0); !ok {
			return fileScore{}, nil, false
		}
		from, last = 0, 0
	}
	size := len(m.letters) - base
	if len(m.letters) == len(m.query) || size >= len(m.query) && (size == len(m.query) || m.letters[base+len(m.query)].fold == '.') {
		exact := len(m.letters) == len(m.query)
		if !exact {
			exact = true
			for i, r := range m.query {
				if m.letters[base+i].fold != r {
					exact = false
					break
				}
			}
		}
		if exact {
			best.tier += 2
		}
	}
	if !highlight {
		return best, nil, true
	}
	m.align(from, last)
	// Expand matched scalar positions to complete display graphemes.
	g := uniseg.NewGraphemes(path)
	var spans []highlightSpan
	i := 0
	for i < len(m.positions) && g.Next() {
		start, end := g.Positions()
		if m.letters[m.positions[i]].offset >= end {
			continue
		}
		for i < len(m.positions) && m.letters[m.positions[i]].offset < end {
			i++
		}
		if len(spans) > 0 && spans[len(spans)-1].end == start {
			spans[len(spans)-1].end = end
		} else {
			spans = append(spans, highlightSpan{start, end})
		}
	}
	return best, spans, true
}

func highlightPath(visible string, spans []highlightSpan, restore string) string {
	if len(spans) == 0 {
		return visible
	}
	var b strings.Builder
	pos := 0
	for _, span := range spans {
		if span.start >= len(visible) {
			break
		}
		end := min(span.end, len(visible))
		b.WriteString(visible[pos:span.start])
		b.WriteString("\x1b[1m")
		b.WriteString(visible[span.start:end])
		b.WriteString("\x1b[0m")
		b.WriteString(restore)
		pos = end
	}
	b.WriteString(visible[pos:])
	return b.String()
}
