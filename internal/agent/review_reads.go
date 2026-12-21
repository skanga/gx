package agent

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"gx/internal/model"
)

// Only handles minted for the current review are visible to the reviewer.
type reviewReads struct {
	entries      map[string]*storedReviewAnswer
	calls, bytes int
}

type storedReviewAnswer struct {
	text        string
	resultIndex int
	shown       []string
	sent        []bool
	covered     int
	unreadable  bool
}

const maxReviewReadBytes = 64 << 10

var priorReadTool = model.Tool{Name: "read_prior_result", Description: "Read stored answers for this review by 1-based byte range or literal query. Query matches do not count as reading a range.", Parameters: map[string]any{
	"type": "object", "properties": map[string]any{"handle": map[string]string{"type": "string"}, "start_byte": map[string]string{"type": "integer"}, "byte_count": map[string]string{"type": "integer"}, "query": map[string]string{"type": "string"}}, "required": []string{"handle"},
}}

func (r *reviewReads) add(text string) string {
	if r.entries == nil {
		r.entries = map[string]*storedReviewAnswer{}
	}
	h := "answers-" + strconv.Itoa(len(r.entries)+1)
	r.entries[h] = &storedReviewAnswer{text: text}
	return h
}

func (r *reviewReads) complete() bool {
	for _, entry := range r.entries {
		if entry.covered != len(entry.text) {
			return false
		}
	}
	return true
}

func (r *reviewReads) needsRead() bool {
	if r.calls >= 4 || r.bytes >= maxReviewReadBytes {
		return false
	}
	for _, e := range r.entries {
		if !e.unreadable && e.covered != len(e.text) {
			return true
		}
	}
	return false
}

func (r *reviewReads) read(call model.Call) string {
	if r.calls >= 4 || r.bytes >= maxReviewReadBytes {
		return "Read limit reached: decide now."
	}
	r.calls++
	var args struct {
		Handle string
		Start  *uint64 `json:"start_byte"`
		Count  *uint64 `json:"byte_count"`
		Query  *string
	}
	if call.ArgumentError != "" || json.Unmarshal([]byte(call.Arguments), &args) != nil || args.Handle == "" {
		return "read_prior_result needs a handle, and start_byte or query."
	}
	e := r.entries[args.Handle]
	if e == nil {
		return "No stored answers in this review have that handle."
	}
	if len(e.text) > maxReviewReadBytes {
		e.unreadable = true
		return "The stored answers could not be read."
	}
	room := min(32<<10, maxReviewReadBytes-r.bytes)
	if args.Query != nil {
		var out strings.Builder
		fmt.Fprintf(&out, "<stored_answers_query handle=%q total_bytes=%q>\n", args.Handle, strconv.Itoa(len(e.text)))
		query := *args.Query
		found := false
		for at, matches := 0, 0; query != "" && matches < 20; matches++ {
			i := strings.Index(e.text[at:], query)
			if i < 0 {
				break
			}
			i += at
			start, end := max(0, i-200), min(len(e.text), i+len(query)+200)
			for start > 0 && !utf8.RuneStart(e.text[start]) {
				start--
			}
			for end < len(e.text) && !utf8.RuneStart(e.text[end]) {
				end++
			}
			found = true
			if end-start > room {
				out.WriteString("(a match was found, but it does not fit in this read: read the stored answers by range)\n")
				break
			}
			shown := escapedReviewText(e.text[start:end])
			e.shown = append(e.shown, e.text[start:end])
			fmt.Fprintf(&out, "byte %d: %s\n", i+1, shown)
			room -= end - start
			r.bytes += end - start
			at = i + len(query)
		}
		if !found {
			out.WriteString("(no matches)\n")
		}
		out.WriteString("</stored_answers_query>")
		return out.String()
	}
	start := 0
	if args.Start != nil && *args.Start > 0 {
		start = int(min(*args.Start-1, uint64(len(e.text))))
	}
	if args.Count != nil {
		room = int(min(uint64(room), *args.Count))
	}
	end := min(len(e.text), start+room)
	if e.sent == nil {
		e.sent = make([]bool, len(e.text))
	}
	for i := start; i < end; i++ {
		if !e.sent[i] {
			e.sent[i] = true
			e.covered++
		}
	}
	r.bytes += end - start
	e.shown = append(e.shown, e.text[start:end])
	shown := escapedReviewText(e.text[start:end])
	return fmt.Sprintf("<stored_answers handle=%q start_byte=\"%d\" end_byte=\"%d\" total_bytes=\"%d\">\n%s\n</stored_answers>", args.Handle, start+1, end, len(e.text), shown)
}

func (r *reviewReads) fresh() *reviewReads {
	reset := &reviewReads{entries: make(map[string]*storedReviewAnswer, len(r.entries))}
	for handle, e := range r.entries {
		reset.entries[handle] = &storedReviewAnswer{text: e.text, resultIndex: e.resultIndex}
	}
	return reset
}
