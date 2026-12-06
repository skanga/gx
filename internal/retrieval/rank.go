// Package retrieval ranks toolbox capabilities against the catalog visible to a query.
package retrieval

import (
	"math"
	"sort"
	"strings"
)

type Document struct {
	Key                string
	Identities         []string
	Primary, Secondary []string
}

type field struct {
	length int
	hits   map[string]int
}

func alphanumeric(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9'
}
func tokens(text string, visit func(string)) {
	for i := 0; i < len(text); {
		if !alphanumeric(text[i]) {
			i++
			continue
		}
		start := i
		for i < len(text) && alphanumeric(text[i]) {
			i++
		}
		visit(strings.ToLower(text[start:i]))
	}
}

func index(fields []string, query map[string]bool) field {
	f := field{hits: map[string]int{}}
	for _, text := range fields {
		tokens(text, func(word string) {
			f.length++
			if query[word] {
				f.hits[word]++
			}
		})
	}
	return f
}

func foldASCII(s string) string {
	for i := 0; i < len(s); i++ {
		if s[i] >= 'A' && s[i] <= 'Z' {
			buf := []byte(s)
			for j := i; j < len(buf); j++ {
				if buf[j] >= 'A' && buf[j] <= 'Z' {
					buf[j] += 'a' - 'A'
				}
			}
			return string(buf)
		}
	}
	return s
}

// ContainsIdentity matches a whole tool or server name using ASCII case folding.
func ContainsIdentity(query, name string) bool { return containsFoldedIdentity(foldASCII(query), name) }

func containsFoldedIdentity(query, name string) bool {
	if name == "" {
		return false
	}
	ident := func(b byte) bool { return alphanumeric(b) || b == '_' || b == '-' }
	name = foldASCII(name)
	for pos := 0; pos < len(query); {
		n := strings.Index(query[pos:], name)
		if n < 0 {
			return false
		}
		start := pos + n
		end := start + len(name)
		if (start == 0 || !ident(query[start-1])) && (end == len(query) || !ident(query[end])) {
			return true
		}
		pos = start + 1
	}
	return false
}

type candidate struct {
	position           int
	key                string
	primary, secondary field
	exact              bool
	score              float64
	primaryHits        int
}

func bm25(tf, length int, avg float64) float64 {
	return float64(tf) * 2.2 / (float64(tf) + 1.2*(0.25+0.75*float64(length)/avg))
}

// Rank returns document indexes. A server-scoped query may use secondary
// terms shared by every tool on that server as evidence of a match.
func Rank(query string, docs []Document, scoped bool) []int {
	query = foldASCII(query)
	var terms []string
	wanted := map[string]bool{}
	tokens(query, func(s string) {
		if !wanted[s] {
			wanted[s] = true
			terms = append(terms, s)
		}
	})
	df := map[string]int{}
	candidates := make([]candidate, len(docs))
	var primaryTotal, secondaryTotal int
	for i, d := range docs {
		c := &candidates[i]
		c.position = i
		c.key = foldASCII(d.Key)
		if query == "" {
			continue
		}
		for _, id := range d.Identities {
			if containsFoldedIdentity(query, id) {
				c.exact = true
				break
			}
		}
		c.primary = index(d.Primary, wanted)
		c.secondary = index(d.Secondary, wanted)
		primaryTotal += c.primary.length
		secondaryTotal += c.secondary.length
		for word := range c.primary.hits {
			df[word]++
		}
		for word := range c.secondary.hits {
			if c.primary.hits[word] == 0 {
				df[word]++
			}
		}
	}
	n := float64(max(1, len(docs)))
	avgPrimary, avgSecondary := max(1, float64(primaryTotal)/n), max(1, float64(secondaryTotal)/n)
	hits := candidates[:0]
	for _, c := range candidates {
		secondaryHits := 0
		for _, word := range terms {
			p, s := c.primary.hits[word], c.secondary.hits[word]
			if p+s == 0 {
				continue
			}
			if p > 0 {
				c.primaryHits++
			}
			if s > 0 && (len(word) >= 4 && (scoped || df[word] < len(docs)) || len(word) < 4 && df[word] <= len(docs)/32) {
				secondaryHits++
			}
			idf := math.Log1p((n - float64(df[word]) + 0.5) / (float64(df[word]) + 0.5))
			c.score += idf * (3*bm25(p, c.primary.length, avgPrimary) + bm25(s, c.secondary.length, avgSecondary))
		}
		if query == "" || c.exact || len(terms) == 1 && c.primaryHits > 0 || c.primaryHits+secondaryHits >= 2 {
			hits = append(hits, c)
		}
	}
	sort.SliceStable(hits, func(i, j int) bool {
		a, b := hits[i], hits[j]
		if a.exact != b.exact {
			return a.exact
		}
		if a.score != b.score {
			return a.score > b.score
		}
		if a.primaryHits != b.primaryHits {
			return a.primaryHits > b.primaryHits
		}
		return a.key < b.key
	})
	positions := make([]int, len(hits))
	for i, c := range hits {
		positions[i] = c.position
	}
	return positions
}
