package session

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"gx/internal/session/diff"
)

type savedReviewLine struct {
	Kind string `json:"kind"`
	Old  *int   `json:"old_line"`
	New  *int   `json:"new_line"`
	Text string `json:"text"`
}

type nativeFileReview struct {
	Path      string            `json:"path"`
	Kind      string            `json:"kind"`
	Preview   []savedReviewLine `json:"lines"`
	Rows      []savedReviewLine `json:"review_lines"`
	Added     int               `json:"additions"`
	Removed   int               `json:"deletions"`
	Truncated bool              `json:"truncated"`
	Before    *string           `json:"previous_content"`
	After     *string           `json:"after_content"`
	Lifecycle *struct{}         `json:"lifecycle_id"`
}

type reviewCapture struct {
	nativeFileReview
	bytes, omitted int
	first, last    []savedReviewLine
	before, after  *savedReviewLine
	multipleHunks  bool
}

func (c *reviewCapture) save(row savedReviewLine) {
	if c.omitted != 0 || len(row.Text)+1 > 4*1024*1024-c.bytes {
		c.omitted++
		return
	}
	c.bytes += len(row.Text) + 1
	c.Rows = append(c.Rows, row)
}

func reviewLine(kind, text string, old, next int) savedReviewLine {
	row := savedReviewLine{Kind: kind, Text: text}
	if old > 0 {
		row.Old = &old
	}
	if next > 0 {
		row.New = &next
	}
	if !utf8.ValidString(text) {
		var b strings.Builder
		for len(text) > 0 {
			r, n := utf8.DecodeRuneInString(text)
			if r == utf8.RuneError && n == 1 {
				fmt.Fprintf(&b, "\\x%02x", text[0])
			} else {
				b.WriteString(text[:n])
			}
			text = text[n:]
		}
		row.Text = b.String()
	}
	return row
}

func (c *reviewCapture) change(kind, text string, line int) bool {
	old, next := 0, 0
	switch kind {
	case "deletion":
		old = line
		c.Removed++
	case "addition":
		next = line
		c.Added++
	}
	row := reviewLine(kind, text, old, next)
	c.save(row)
	if len(c.first) < 6 {
		c.first = append(c.first, row)
	}
	if len(c.last) == 2 {
		c.last[0] = c.last[1]
		c.last = c.last[:1]
	}
	c.last = append(c.last, row)
	return true
}

func (c *reviewCapture) context(lines []string, oldStart, newStart int, preceding, following, computed bool) bool {
	if len(lines) == 0 {
		return true
	}
	if preceding && following {
		c.multipleHunks = true
	}
	head, tail := 0, len(lines)
	if preceding {
		head = min(5, tail)
	}
	if following {
		tail = max(head, tail-5)
	}
	for i, text := range lines {
		if i >= head && i < tail {
			if i == head {
				c.save(savedReviewLine{Kind: "elision", Text: fmt.Sprintf("%d unchanged lines ⋯", tail-head)})
			}
			continue
		}
		row := reviewLine("context", text, oldStart+i, newStart+i)
		c.save(row)
		if computed && !preceding && i == len(lines)-1 {
			c.before = &row
		}
		if computed && !following && i == 0 {
			c.after = &row
		}
	}
	return true
}

func (c *reviewCapture) preview() []savedReviewLine {
	n := c.Added + c.Removed
	if n == 0 {
		return []savedReviewLine{{Kind: "notice", Text: "No changes"}}
	}
	if n > 6 {
		a, d := c.Added, c.Removed
		for _, group := range [][]savedReviewLine{c.first[:3], c.last} {
			for _, row := range group {
				if row.Kind == "addition" {
					a--
				} else {
					d--
				}
			}
		}
		label := "⋯"
		if a > 0 {
			label += fmt.Sprintf(" +%d", a)
		}
		if d > 0 {
			label += fmt.Sprintf(" -%d", d)
		}
		c.Truncated = true
		rows := append(c.first[:3:3], savedReviewLine{Kind: "elision", Text: label + " omitted"})
		return append(rows, c.last...)
	}
	rows := c.first
	contextCount := 0
	if c.before != nil {
		contextCount++
	}
	if c.after != nil {
		contextCount++
	}
	if !c.multipleHunks && n+contextCount <= 6 {
		if c.before != nil {
			rows = append([]savedReviewLine{*c.before}, rows...)
		}
		if c.after != nil {
			rows = append(rows, *c.after)
		}
	}
	return rows
}

func previewText(text string) (string, bool) {
	var b strings.Builder
	boundary := 0
	for _, r := range text {
		switch {
		case r < 32 || r == 127:
			fmt.Fprintf(&b, "\\x%02x", r)
		case r >= 0x80 && r <= 0x9f || r >= 0x200b && r <= 0x200f || r >= 0x2028 && r <= 0x202e || r >= 0x2060 && r <= 0x206f || r == 0xfeff:
			fmt.Fprintf(&b, "\\u{%04x}", r)
		default:
			b.WriteRune(r)
		}
		if b.Len() > 4096 {
			return b.String()[:boundary] + "...", true
		}
		if b.Len() <= 4093 {
			boundary = b.Len()
		}
	}
	return b.String(), false
}

func (op Operation) fileReview() (json.RawMessage, error) {
	if op.CheckpointFileReview != nil {
		return op.CheckpointFileReview, nil
	}
	if op.Edit == nil || op.Status != "completed" && op.Status != "success" {
		return nil, nil
	}
	e := op.Edit
	var c reviewCapture
	c.Path, c.Kind = e.Path, "edited"
	if e.Created {
		c.Kind = "added"
	}
	diff.WalkReview(context.Background(), e.Before, e.After, c.change, c.context)
	if c.omitted > 0 {
		c.Rows = append(c.Rows, savedReviewLine{Kind: "notice", Text: fmt.Sprintf("%d more rows not saved ⋯", c.omitted)})
	}
	c.Preview = c.preview()
	for i, row := range c.Preview {
		text, truncated := previewText(row.Text)
		c.Preview[i].Text = text
		c.Truncated = c.Truncated || truncated
	}
	return json.Marshal(c.nativeFileReview)
}
