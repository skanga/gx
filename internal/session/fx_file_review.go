package session

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"gx/internal/jsonwire"
	"gx/internal/model"
)

type fxReviewLine struct {
	Kind string                `json:"kind"`
	Old  *uint32               `json:"old_line"`
	New  *uint32               `json:"new_line"`
	Text *jsonwire.DurableText `json:"text"`
}

type fxFileReview struct {
	CallID    string `json:"call_id"`
	Lifecycle struct {
		Turn *uint64 `json:"turn_id"`
		Call string  `json:"call_id"`
	} `json:"lifecycle_id"`
	Rows []fxReviewLine `json:"rows"`
}

// Decode known fields once, using fx's case-sensitive wire names. Future
// writers can add fields without changing the meaning of an existing review.
func decodeFXFields(data json.RawMessage, fields map[string]any) bool {
	d := json.NewDecoder(bytes.NewReader(data))
	if start, _ := d.Token(); start != json.Delim('{') {
		return false
	}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			return false
		}
		name, ok := key.(string)
		if !ok {
			return false
		}
		target, known := fields[name]
		var ignored json.RawMessage
		if !known {
			target = &ignored
		}
		if target == nil || d.Decode(target) != nil {
			return false
		}
		if known {
			fields[name] = nil
		}
	}
	return true
}

func readFXFileReview(data json.RawMessage) *fxFileReview {
	var review fxFileReview
	var lifecycle json.RawMessage
	var rows []json.RawMessage
	if !jsonwire.Valid(data) || !decodeFXFields(data, map[string]any{
		"call_id": &review.CallID, "lifecycle_id": &lifecycle, "rows": &rows,
	}) || rows == nil || !decodeFXFields(lifecycle, map[string]any{
		"turn_id": &review.Lifecycle.Turn, "call_id": &review.Lifecycle.Call,
	}) {
		return nil
	}
	if len(review.CallID) == 0 || len(review.CallID) > 256 || review.Lifecycle.Turn == nil || len(review.Lifecycle.Call) == 0 || len(review.Lifecycle.Call) > 256 {
		return nil
	}
	review.Rows = make([]fxReviewLine, len(rows))
	for i, raw := range rows {
		line := &review.Rows[i]
		if !decodeFXFields(raw, map[string]any{"kind": &line.Kind, "old_line": &line.Old, "new_line": &line.New, "text": &line.Text}) || line.Text == nil || len(*line.Text) > 64<<20 {
			return nil
		}
		switch line.Kind {
		case "addition", "deletion", "context", "elision", "notice":
		default:
			return nil
		}
	}
	return &review
}

// The stream may provide a second review or an edit whose full contents were
// already saved. fx attaches only the first review with no competing source.
func (review *fxFileReview) attach(result *InspectResult) {
	if result.ResultMetadata == nil || len(result.Presentation) == 0 {
		return
	}
	var p map[string]json.RawMessage
	if json.Unmarshal(result.Presentation, &p) != nil || p == nil {
		return
	}
	for _, key := range []string{"review_lines", "lifecycle_id", "previous_content", "after_content", "content_handle"} {
		if value := p[key]; value != nil && string(value) != "null" {
			return
		}
	}
	p["review_lines"], _ = json.Marshal(review.Rows)
	p["lifecycle_id"], _ = json.Marshal(review.Lifecycle)
	result.Presentation, _ = json.Marshal(p)
}

func (op Operation) savedFilePresentation() json.RawMessage {
	if op.Legacy != nil && op.Legacy.ResultMetadata != nil {
		return op.Legacy.Presentation
	}
	return op.CheckpointFileReview
}

// EditSummary recovers the original change counts even when a checkpoint
// holds only the bounded review and no undo snapshots.
func (op Operation) EditSummary() *EditSummary {
	if op.Edit != nil {
		_, summary := FormatEditWithSummary(*op.Edit)
		return &summary
	}
	raw := op.savedFilePresentation()
	var p struct {
		Path                 jsonwire.DurableText
		Additions, Deletions *int
	}
	if len(raw) == 0 || json.Unmarshal(raw, &p) != nil || p.Path == "" || p.Additions == nil || p.Deletions == nil || *p.Additions < 0 || *p.Deletions < 0 {
		return nil
	}
	return &EditSummary{Path: string(p.Path), Added: *p.Additions, Removed: *p.Deletions}
}

// ImportedFileReview renders saved presentation data without treating the
// displayed context as a complete file that gx could restore with undo.
func (op Operation) ImportedFileReview() (string, string) {
	raw := op.savedFilePresentation()
	if len(raw) == 0 {
		return "", ""
	}
	var p struct {
		Path      jsonwire.DurableText
		Lines     []fxReviewLine
		Full      []fxReviewLine  `json:"review_lines"`
		Before    json.RawMessage `json:"previous_content"`
		After     json.RawMessage `json:"after_content"`
		Truncated bool
	}
	if json.Unmarshal(raw, &p) != nil || p.Path == "" {
		return "", ""
	}
	before, beforeErr := fxSnapshotBytes(p.Before)
	after, afterErr := fxSnapshotBytes(p.After)
	if op.Legacy != nil && op.Legacy.DiffContent != nil {
		pack := op.Legacy.DiffContent
		before, after = pack.Before, pack.After
	}
	if after != nil && beforeErr == nil && afterErr == nil {
		return string(p.Path), FormatEdit(model.Edit{Path: string(p.Path), Before: string(before), After: string(after), Created: before == nil})
	}
	lines := p.Full
	if lines == nil {
		lines = p.Lines
	}
	if lines == nil {
		return "", ""
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n", p.Path)
	for _, line := range lines {
		if line.Text == nil {
			continue
		}
		prefix := " "
		switch line.Kind {
		case "addition":
			prefix = "+"
		case "deletion":
			prefix = "-"
		case "elision", "notice":
			prefix = ""
		}
		b.WriteString(prefix)
		b.WriteString(string(*line.Text))
		b.WriteByte('\n')
	}
	if p.Full == nil && p.Truncated {
		b.WriteString("[truncated edit preview]\n")
	}
	return string(p.Path), b.String()
}
