package session

import (
	"strconv"
	"strings"
)

// CompactionNotes counts the distinct tool IDs and sections covered by the
// streamed summary. Only the beginning of a line can identify either.
type CompactionNotes struct {
	first    int
	tools    []bool
	covered  int
	sections map[string]bool
	fold     bool
	line     [64]byte
	length   int
	done     bool
}

func (s *Session) CompactionNotes(start, end int) *CompactionNotes {
	s.mu.Lock()
	defer s.mu.Unlock()
	first, count := 1, 0
	for i, m := range s.state.Messages[:end] {
		if i < start {
			first += len(m.Calls)
		} else {
			count += len(m.Calls)
		}
	}
	return &CompactionNotes{first: first, tools: make([]bool, count), sections: make(map[string]bool), fold: start > 0 && !s.memory}
}

func (n *CompactionNotes) EndLine() {
	if !n.done && n.length > 0 {
		n.readLine()
	}
	n.length, n.done = 0, false
}

func (n *CompactionNotes) Feed(text string) int {
	for i := 0; i < len(text); i++ {
		c := text[i]
		if c == '\n' {
			n.EndLine()
			continue
		}
		if n.done {
			continue
		}
		n.line[n.length] = c
		n.length++
		if c == ':' || n.length == len(n.line) {
			n.done = n.readLine() || n.length == len(n.line)
		}
	}
	return n.Percent()
}

func (n *CompactionNotes) readLine() bool {
	plain := strings.ReplaceAll(strings.TrimLeft(strings.TrimSpace(string(n.line[:n.length])), "#-*> \t"), "**", "")
	if m := toolHeading.FindStringSubmatch(plain); m != nil {
		first, err := strconv.Atoi(m[1])
		if err != nil {
			return false
		}
		last := first
		if m[2] != "" {
			last, err = strconv.Atoi(m[2])
			if err != nil {
				return false
			}
		}
		for i := max(first, n.first); i <= min(last, n.first+len(n.tools)-1); i++ {
			if !n.tools[i-n.first] {
				n.tools[i-n.first] = true
				n.covered++
			}
		}
		return true
	}
	if m := sectionStart.FindStringSubmatch(plain); m != nil {
		key := strings.ToLower(strings.Fields(m[1])[0])
		if key != "work" && (key != "earlier" || n.fold) {
			n.sections[key] = true
		}
		return true
	}
	return false
}

func (n *CompactionNotes) Percent() int {
	sections := 5
	if n.fold {
		sections++
	}
	weight := max(3*sections, len(n.tools))
	done := 3*n.covered + weight*len(n.sections)/sections
	return done * 100 / (3*len(n.tools) + weight)
}
