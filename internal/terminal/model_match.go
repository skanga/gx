package terminal

import (
	"strings"
	"unicode/utf8"
)

// modelMatch ranks the full ID and the name after its last slash. At equal
// strength a full-ID match wins, then the provider's catalog order.
func modelMatch(id, query string) int {
	return menuMatch(query, 2, id, id[strings.LastIndexByte(id, '/')+1:])
}

func menuFold(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' {
			b := []byte(s)
			for ; i < len(b); i++ {
				if b[i] >= 'A' && b[i] <= 'Z' {
					b[i] += 'a' - 'A'
				}
			}
			return string(b)
		}
	}
	return s
}

func menuDigit(r rune) bool { return r >= '0' && r <= '9' }
func menuWord(r rune) bool  { return r >= utf8.RuneSelf || r >= 'a' && r <= 'z' || menuDigit(r) }

func menuLetters(s string) string {
	return strings.Map(func(r rune) rune {
		if menuWord(r) {
			return r
		}
		return -1
	}, s)
}

func menuSubsequence(field, letters string) bool {
	first := true
	var prev rune
	for _, r := range field {
		start := !menuWord(prev) || menuDigit(prev) != menuDigit(r)
		prev = r
		next, width := utf8.DecodeRuneInString(letters)
		if (first && !start) || r != next {
			continue
		}
		first = false
		letters = letters[width:]
		if letters == "" {
			return true
		}
	}
	return false
}

// menuMatch ranks exact names, name prefixes, substrings, normalized words,
// and word-start subsequences. Lower field indices break ties within a tier.
// The first names fields are identifiers. Remaining fields are prose or paths.
func menuMatch(query string, names int, fields ...string) int {
	q := menuFold(strings.Trim(query, " \t\r\n"))
	n := len(fields)
	if q == "" {
		return 5 * n
	}
	best := 0
	for i, field := range fields {
		field = menuFold(field)
		fields[i] = field
		switch {
		case i < names && field == q:
			return 5*n - i
		case i < names && strings.HasPrefix(field, q):
			best = max(best, 4*n-i)
		case strings.Contains(field, q):
			best = max(best, 3*n-i)
		}
	}
	if best > 0 || utf8.RuneCountInString(q) > 64 {
		return best
	}
	tier, firstField := 2, n
	for _, word := range strings.FieldsFunc(q, func(r rune) bool { return strings.ContainsRune(" \t\r\n", r) }) {
		letters := menuLetters(word)
		if letters == "" {
			continue
		}
		bestField, fuzzyField := n, n
		for i, field := range fields {
			if i < names {
				if strings.Contains(menuLetters(field), letters) {
					bestField = i
					break
				}
				if fuzzyField == n && menuSubsequence(field, letters) {
					fuzzyField = i
				}
			} else if strings.Contains(field, word) {
				bestField = i
				break
			}
		}
		if bestField == n {
			if fuzzyField == n {
				return 0
			}
			tier, bestField = 1, fuzzyField
		}
		firstField = min(firstField, bestField)
	}
	if firstField == n {
		return 0
	}
	return tier*n - firstField
}

// menuFilter keeps source order. The first literal match discards earlier
// fallback results and excludes subsequent word or subsequence matches.
type menuFilter[T any] struct {
	rows    []T
	literal bool
}

func (f *menuFilter[T]) add(item T, query string, names int, fields ...string) {
	score := menuMatch(query, names, fields...)
	if score > 2*len(fields) {
		if !f.literal {
			f.rows = f.rows[:0]
			f.literal = true
		}
	} else if score == 0 || f.literal {
		return
	}
	f.rows = append(f.rows, item)
}
