package terminal

import (
	"strings"
	"unicode/utf8"
)

// modelMatch ranks the full ID and the name after its last slash. At equal
// strength a full-ID match wins, then the provider's catalog order.
func modelMatch(id, query string) int {
	fold := func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + ('a' - 'A')
		}
		return r
	}
	id = strings.Map(fold, id)
	query = strings.Map(fold, strings.TrimSpace(query))
	if query == "" {
		return 10
	}
	best := 0
	for i, field := range []string{id, id[strings.LastIndexByte(id, '/')+1:]} {
		var score int
		switch {
		case field == query:
			score = 10
		case strings.HasPrefix(field, query):
			score = 8
		case strings.Contains(field, query):
			score = 6
		}
		best = max(best, score-i)
	}
	if best > 0 || utf8.RuneCountInString(query) > 64 {
		return best
	}
	isDigit := func(r rune) bool { return r >= '0' && r <= '9' }
	isWord := func(r rune) bool { return r >= utf8.RuneSelf || r >= 'a' && r <= 'z' || isDigit(r) }
	strip := func(r rune) rune {
		if !isWord(r) {
			return -1
		}
		return r
	}
	compact := strings.Map(strip, id)
	best = 0
	for _, word := range strings.Fields(query) {
		letters := []rune(strings.Map(strip, word))
		if len(letters) == 0 {
			continue
		}
		if strings.Contains(compact, string(letters)) {
			if best == 0 {
				best = 4
			}
			continue
		}
		at := 0
		var last rune
		for _, r := range id {
			start := !isWord(last) || isDigit(last) != isDigit(r)
			last = r
			if (at > 0 || start) && letters[at] == r {
				at++
				if at == len(letters) {
					break
				}
			}
		}
		if at < len(letters) {
			return 0
		}
		best = 2
	}
	return best
}
