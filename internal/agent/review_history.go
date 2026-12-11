package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"gx/internal/model"
	"gx/internal/session"
)

const reviewOmission = " ...[evidence omitted]... "

func escapedReviewText(s string) string {
	var b strings.Builder
	for len(s) > 0 {
		r, n := utf8.DecodeRuneInString(s)
		switch {
		case r < 0x20 || r == 0x7f || r == utf8.RuneError && n == 1:
			fmt.Fprintf(&b, "\\x%02x", s[0])
		case questionEscape(r):
			fmt.Fprintf(&b, "\\u{%04x}", r)
		default:
			b.WriteString(s[:n])
		}
		s = s[n:]
	}
	return b.String()
}

// Escape control characters before applying the byte limit, so text from
// tools cannot introduce a new evidence field. Only the ends of oversized
// inputs can survive the cut.
func boundedReviewText(text string, limit int) (string, bool) {

	head, tail := text, text
	if len(text) <= 2*limit {
		shown := escapedReviewText(text)
		if len(shown) <= limit {
			return shown, true
		}
		head, tail = shown, shown
	} else {
		head, tail = escapedReviewText(text[:limit]), escapedReviewText(text[len(text)-limit:])
	}
	keep := limit - len(reviewOmission)
	a, b := min(len(head), keep/2), max(0, len(tail)-(keep-keep/2))
	for a < len(head) && a > 0 && !utf8.RuneStart(head[a]) {
		a--
	}
	for b < len(tail) && !utf8.RuneStart(tail[b]) {
		b++
	}
	return head[:a] + reviewOmission + tail[b:], false
}

func answerList(items []string, head, tail int) string {
	parts := append([]string(nil), items[:head]...)
	if n := len(items) - head - tail; n > 0 {
		parts = append(parts, fmt.Sprintf("...[%d omitted]...", n))
	}
	parts = append(parts, items[len(items)-tail:]...)
	return "[" + strings.Join(parts, ",") + "]"
}

func reviewAnswerLists(ctx context.Context, pairs []model.QuestionAnswer) (string, string, bool) {
	const limit = 1024
	itemCap := limit - len("[],...["+strconv.Itoa(len(pairs))+" omitted]...")
	answers, questions := make([]string, len(pairs)), make([]string, len(pairs))
	complete := true
	for i, p := range pairs {
		if ctx.Err() != nil {
			return "", "", false
		}
		for _, v := range []struct {
			value string
			dst   *string
		}{{p.Answer, &answers[i]}, {p.Question, &questions[i]}} {
			raw, _ := json.Marshal(v.value)
			shown, ok := boundedReviewText(string(raw), itemCap)
			*v.dst = shown
			complete = complete && ok
		}
	}
	head, tail := 0, 0
	fits := func(h, t int) bool {
		return len(answerList(answers, h, t)) <= limit && len(answerList(questions, h, t)) <= limit
	}
	for head+tail < len(pairs) {
		if ctx.Err() != nil {
			return "", "", false
		}
		canHead, canTail := fits(head+1, tail), fits(head, tail+1)
		if canHead && ((head+tail)%2 == 0 || !canTail) {
			head++
		} else if canTail {
			tail++
		} else {
			break
		}
	}
	return answerList(answers, head, tail), answerList(questions, head, tail), complete && head+tail == len(pairs)
}

func priorReviewEvidence(ctx context.Context, results []session.ReviewResult, older bool, limit uint64) (string, *reviewReads) {
	reads := &reviewReads{}
	handles := make([]string, len(results))
	for i, r := range results {
		if ctx.Err() != nil {
			return "", reads
		}
		if r.Answered && !toolOutputFits(r.Tool, r.Content, limit) && len(model.DecodeQuestionAnswers(r.Content)) > 0 {
			handles[i] = reads.add(r.Content)
			reads.entries[handles[i]].resultIndex = i
		}
		pair := []model.Message{{Role: "assistant", Calls: []model.Call{{ID: r.ID, Name: r.Tool}}}, {Role: "tool", ToolCallID: r.ID, Content: r.Content}}
		projectToolOutput(pair, limit)
		results[i].Content = pair[1].Content
	}
	const totalLimit = 8192
	rendered := make([]string, len(results))
	incomplete := older
	used, count := 0, 0
	for i := len(results) - 1; i >= 0; i-- {
		if ctx.Err() != nil {
			return "", reads
		}
		r := results[i]
		var b strings.Builder
		field := func(label, value string, limit int) {
			s, ok := boundedReviewText(value, limit)
			fmt.Fprintf(&b, "prior_tool_result[%d].%s: %s\n", i, label, s)
			if !ok {
				incomplete = true
			}
		}
		field("tool_call_id", r.ID, 512)
		field("tool", r.Tool, 512)
		var answers []model.QuestionAnswer
		if r.Answered {
			answers = model.DecodeQuestionAnswers(r.Content)
		}
		if h := handles[i]; h != "" {
			field("stored_answers_untrusted", r.Content, 1024)
			field("stored_answers_handle", h, 512)
			fmt.Fprintf(&b, "prior_tool_result[%d].stored_answers_bytes: %d\n", i, len(reads.entries[h].text))
			incomplete = true
		} else if len(answers) > 0 {
			a, q, ok := reviewAnswerLists(ctx, answers)
			fmt.Fprintf(&b, "prior_tool_result[%d].user_answer: %s\nprior_tool_result[%d].questions_untrusted: %s\n", i, a, i, q)
			if !ok {
				incomplete = true
			}
		} else {
			field("content_untrusted", r.Content, 1024)
		}
		if used+b.Len() <= totalLimit {
			rendered[i] = b.String()
			used += b.Len()
			count++
		} else {
			incomplete = true
		}
	}
	return strings.Join(rendered, "") + fmt.Sprintf("prior_tool_results_serialized: %d\nprior_tool_results_selected_not_serialized: %d\nprior_tool_results_older_omitted: %t\nprior_tool_result_evidence_incomplete: %t\n", count, len(results)-count, older, incomplete), reads
}
