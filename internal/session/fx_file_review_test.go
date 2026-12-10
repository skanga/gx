package session

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestFXFileReviewFields(t *testing.T) {
	const record = `{"call_id":"edit","lifecycle_id":{"turn_id":0,"call_id":"source"},"rows":[{"kind":"addition","new_line":3,"text":"saved"}],"future":1,"future":2}`
	review := readFXFileReview([]byte(record))
	if review == nil || *review.Rows[0].New != 3 || review.Lifecycle.Call != "source" {
		t.Fatal(review)
	}
	for _, pair := range [][2]string{
		{`"call_id":"edit"`, `"CALL_ID":"edit"`},
		{`"turn_id":0`, `"turn_id":0,"turn_id":1`},
		{`"new_line":3`, `"new_line":-3`},
		{`"new_line":3`, `"new_line":null,"new_line":3`},
		{`"addition"`, `"added"`},
		{`"saved"`, `null`},
	} {
		if readFXFileReview([]byte(strings.Replace(record, pair[0], pair[1], 1))) != nil {
			t.Errorf("accepted invalid field %s", pair[1])
		}
	}
	for _, source := range []string{"previous_content", "after_content", "review_lines", "content_handle", "lifecycle_id"} {
		before := json.RawMessage(`{"path":"a","` + source + `":""}`)
		result := InspectResult{ResultMetadata: &ResultMetadata{Presentation: before}}
		review.attach(&result)
		if string(result.Presentation) != string(before) {
			t.Errorf("replaced %s", source)
		}
	}
}

func TestCheckpointFileReviewSources(t *testing.T) {
	const preview = `{"path":"sum.go","kind":"edited","lines":[],"additions":1,"deletions":0,"truncated":true,"previous_content":null,"after_content":null,"lifecycle_id":null`
	const row = `{"kind":"addition","old_line":null,"new_line":1,"text":"fixed"}`
	for _, tc := range []struct {
		fields string
		valid  bool
	}{
		{`,"review_lines":[` + row + `]`, true},
		{`,"content_handle":"diff-saved.json"`, true},
		{`,"content_handle":"other.json"`, false},
		{`,"content_handle":"diff-saved.json","review_lines":[]`, false},
		{`,"review_lines":[{"text":"fixed"}]`, false},
		{`,"truncated":false`, false},
	} {
		raw := json.RawMessage(preview + tc.fields + "}")
		if got := validCheckpointFileReview(raw); got != tc.valid {
			t.Errorf("%s: valid = %v", tc.fields, got)
		}
	}
	raw := json.RawMessage(preview + `,"review_lines":[` + row + `]}`)
	op := Operation{CheckpointFileReview: raw}
	if path, patch := op.ImportedFileReview(); path != "sum.go" || patch != "sum.go\n+fixed\n" {
		t.Fatal(path, patch)
	}
}
