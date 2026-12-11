package jsonwire

import (
	"encoding/json"
	"testing"
)

func TestDurableText(t *testing.T) {
	for _, s := range []string{"", "hello\n🌱", "\xff\x00", "bad\xfftail"} {
		raw, err := json.Marshal(DurableText(s))
		if err != nil {
			t.Fatal(err)
		}
		var got DurableText
		if err := json.Unmarshal(raw, &got); err != nil || string(got) != s {
			t.Fatalf("decode %s = %q, %v", raw, got, err)
		}
	}
	for _, raw := range []string{
		`{"encoding":"base64","data":"aGk="}`,
		`{"encoding":"base64","data":"/wA"}`,
		`{"encoding":"base64","data":"***="}`,
		`{"data":"/wA=","encoding":"base64"}`,
		`{"encoding":"base64","data":"/wA=","extra":true}`,
	} {
		var text DurableText
		if err := json.Unmarshal([]byte(raw), &text); err == nil {
			t.Fatalf("accepted %s", raw)
		}
	}
}
