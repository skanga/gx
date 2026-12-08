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
