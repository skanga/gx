package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"
	"unicode/utf8"
)

const excerptBytes = 3000

func tokenClass(c byte) int {
	switch {
	case c >= '0' && c <= '9':
		return 1
	case c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z' || c >= 128:
		return 2
	default:
		return 0
	}
}

func archiveWords(text string, visit func(int, string)) {
	for i := 0; i < len(text); {
		if text[i] == '\\' && i+1 < len(text) && strings.ContainsRune("ntr", rune(text[i+1])) {
			i += 2
			continue
		}
		k := tokenClass(text[i])
		if k == 0 {
			i++
			continue
		}
		start := i
		for i < len(text) && tokenClass(text[i]) == k {
			i++
		}
		word := strings.ToLower(text[start:i])
		if len(word) > 3 && strings.HasSuffix(word, "s") && !strings.HasSuffix(word, "ss") {
			word = word[:len(word)-1]
		}
		visit(start, word)
	}
}

type savedDoc struct {
	kind           byte
	number, length int
	title, body    string
	counts         []int
	phrases        []bool
	score          float64
}

type archiveQuery struct {
	terms map[string]int
	words [][]int
}

func makeArchiveQuery(phrases []string) archiveQuery {
	q := archiveQuery{terms: map[string]int{}}
	for _, phrase := range phrases {
		var words []int
		archiveWords(phrase, func(_ int, word string) {
			id, ok := q.terms[word]
			if !ok {
				if len(q.terms) >= 32 {
					return
				}
				id = len(q.terms)
				q.terms[word] = id
			}
			words = append(words, id)
		})
		q.words = append(q.words, words)
	}
	return q
}

func (d *savedDoc) count(text string, weight int, q archiveQuery) {
	progress := make([]int, len(q.words))
	archiveWords(text, func(_ int, word string) {
		d.length++
		id, ok := q.terms[word]
		if !ok {
			clear(progress)
			return
		}
		d.counts[id] += weight
		for j, phrase := range q.words {
			if len(phrase) < 2 || d.phrases[j] {
				continue
			}
			if phrase[progress[j]] == id {
				progress[j]++
			} else if phrase[0] == id {
				progress[j] = 1
			} else {
				progress[j] = 0
			}
			if progress[j] == len(phrase) {
				d.phrases[j] = true
			}
		}
	})
}

// SearchArchive ranks only records visible at this session's last checkpoint.
func (s *Session) SearchArchive(phrases []string) (string, error) {
	q := makeArchiveQuery(phrases)
	if len(q.terms) == 0 {
		return "", errors.New("EmptySearch")
	}
	s.mu.Lock()
	state := s.state
	s.mu.Unlock()
	var docs []savedDoc
	df := make([]int, len(q.terms))
	total := 0
	records := fxArchiveRecords(state)
	add := func(kind byte, number int, text string) {
		id := fmt.Sprintf("%c%d", kind, number)
		if original, ok := records[id]; ok {
			text = original
			delete(records, id)
		}
		title, body, _ := strings.Cut(text, "\n")
		d := savedDoc{kind: kind, number: number, title: title, body: body, counts: make([]int, len(df)), phrases: make([]bool, len(phrases))}
		d.count(title, 3, q)
		d.count(body, 1, q)
		for i, n := range d.counts {
			if n > 0 {
				df[i]++
			}
		}
		total += d.length
		docs = append(docs, d)
	}
	if n := len(state.Checkpoints); n > 0 && state.Checkpoints[n-1].FX == nil {
		visitTranscriptRecords(state, 0, 0, add)
	}
	if n := len(state.Checkpoints); n > 0 && state.Checkpoints[n-1].FX == nil && state.Checkpoints[n-1].Folded {
		for i := 1; i < n; i++ {
			add('L', i, fmt.Sprintf("L%d earlier compaction\n%s", i, ledgerText(state, i-1)))
		}
	}
	for id, text := range records {
		number, _ := strconv.Atoi(id[1:])
		add(id[0], number, text)
	}
	weights := make([]float64, len(df))
	for i, n := range df {
		weights[i] = math.Log1p((float64(len(docs)-n) + 0.5) / (float64(n) + 0.5))
	}
	average := max(1, float64(total)/float64(max(1, len(docs))))
	for j := range docs {
		d := &docs[j]
		for i, f := range d.counts {
			freq := float64(f)
			d.score += weights[i] * freq * 2.2 / (freq + 1.2*(0.25+0.75*float64(d.length)/average))
		}
		for i, hit := range d.phrases {
			if hit {
				for _, term := range q.words[i] {
					d.score += weights[term]
				}
			}
		}
	}
	sort.Slice(docs, func(i, j int) bool {
		a, b := docs[i], docs[j]
		if a.score != b.score {
			return a.score > b.score
		}
		if a.kind != b.kind {
			return strings.IndexByte("MTL", a.kind) < strings.IndexByte("MTL", b.kind)
		}
		return a.number > b.number
	})
	matches := 0
	for matches < min(5, len(docs)) && docs[matches].score > 0 {
		matches++
	}
	var out strings.Builder
	queryJSON, _ := json.Marshal(phrases)
	fmt.Fprintf(&out, "<saved_search query=%s matches=\"%d\">\n", queryJSON, matches)
	if matches == 0 {
		out.WriteString("(no saved turns or tool calls match)\n")
	} else {
		writeArchiveCoverage(&out, q, phrases, docs)
	}
	for j, d := range docs[:matches] {
		fmt.Fprintf(&out, "\n[%d] %s\n", j+1, d.title)
		start, end := archiveExcerpt(d.body, q, weights)
		if end-start < len(d.body) {
			fmt.Fprintf(&out, "(bytes %d–%d of %d; open %c%d for all of it)\n", len(d.title)+2+start, len(d.title)+1+end, len(d.title)+1+len(d.body), d.kind, d.number)
		}
		out.WriteString(strings.TrimRight(d.body[start:end], "\n"))
		out.WriteByte('\n')
	}
	out.WriteString("</saved_search>\n")
	if matches > 0 {
		out.WriteString("Open a turn, tool call or earlier compaction by its ID with read_tool_result.\n")
	}
	return out.String(), nil
}

func writeArchiveCoverage(out *strings.Builder, q archiveQuery, phrases []string, docs []savedDoc) {
	anyComplete := false
	for i, words := range q.words {
		if len(words) == 0 {
			continue
		}
		fmt.Fprintf(out, "Every word of %q is in ", phrases[i])
		var parts []string
		for _, kind := range []byte{'M', 'T', 'L'} {
			var numbers []int
			for _, d := range docs {
				if d.kind != kind {
					continue
				}
				all := true
				for _, term := range words {
					if d.counts[term] == 0 {
						all = false
						break
					}
				}
				if all {
					numbers = append(numbers, d.number)
				}
			}
			if len(numbers) == 0 {
				continue
			}
			noun := map[byte]string{'M': "turn", 'T': "tool call", 'L': "earlier compaction"}[kind]
			if len(numbers) == 1 {
				parts = append(parts, fmt.Sprintf("1 %s (%c%d)", noun, kind, numbers[0]))
			} else {
				parts = append(parts, fmt.Sprintf("%d %ss (first %c%d, last %c%d)", len(numbers), noun, kind, slices.Min(numbers), kind, slices.Max(numbers)))
			}
		}
		if len(parts) > 0 {
			anyComplete = true
		}
		if len(parts) == 0 {
			parts = append(parts, "no saved record")
		}
		out.WriteString(strings.Join(parts, ", "))
		out.WriteString(".\n")
	}
	if anyComplete {
		out.WriteString("IDs count up in time order: a lower number came earlier.\n")
	}
}

func archiveExcerpt(body string, q archiveQuery, weights []float64) (int, int) {
	if len(body) <= excerptBytes {
		return 0, len(body)
	}
	type hit struct{ at, term int }
	var hits []hit
	archiveWords(body, func(at int, word string) {
		if id, ok := q.terms[word]; ok {
			hits = append(hits, hit{at, id})
		}
	})
	counts := make([]int, len(weights))
	right, firstHit, lastHit := 0, 0, 0
	score, best := 0.0, -1.0
	for _, left := range hits {
		for right < len(hits) && hits[right].at-left.at < excerptBytes*3/4 {
			id := hits[right].term
			if counts[id] == 0 {
				score += weights[id]
			}
			counts[id]++
			right++
		}
		if score > best {
			best = score
			firstHit, lastHit = left.at, hits[right-1].at
		}
		counts[left.term]--
		if counts[left.term] == 0 {
			score -= weights[left.term]
		}
	}
	center := (firstHit + lastHit) / 2
	start := min(max(0, center-excerptBytes/2), len(body)-excerptBytes)
	end := start + excerptBytes
	if start > 0 {
		nearby := body[start:min(firstHit, start+excerptBytes/4)]
		for i := 0; i < len(nearby); i++ {
			if nearby[i] == '\n' {
				start += i + 1
				break
			}
			if strings.HasPrefix(nearby[i:], `\n`) {
				start += i + 2
				break
			}
		}
	}
	if end < len(body) {
		tail := max(lastHit, end-excerptBytes/4)
		nearby := body[tail:end]
		line := strings.LastIndexByte(nearby, '\n')
		escaped := strings.LastIndex(nearby, `\n`)
		if line >= 0 || escaped >= 0 {
			boundary := line + 1
			if escaped >= 0 {
				boundary = max(boundary, escaped+2)
			}
			end = tail + boundary
		}
	}
	for !utf8.RuneStart(body[start]) {
		start++
	}
	for end < len(body) && !utf8.RuneStart(body[end]) {
		end--
	}
	return start, end
}
