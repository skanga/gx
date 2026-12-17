package acp

import (
	"encoding/json"
	"testing"
)

func TestClientInstructionsExactBlockFields(t *testing.T) {
	for _, tc := range []struct{ input, want string }{
		{`[{"Type":"text","Text":"ignore"}]`, ""},
		{`[{"type":"text","TEXT":"ignore"}]`, ""},
		{`[{"type":"text","text":"keep","Text":"ignore","Type":"image"}]`, "keep"},
		{`[{"type":"text","text":"first","TEXT":false},{"type":"text","text":"second"}]`, "first\n\nsecond"},
	} {
		for _, extension := range []bool{false, true} {
			standard, extra := json.RawMessage(tc.input), json.RawMessage(nil)
			if extension {
				standard, extra = extra, standard
			}
			got, err := clientInstructions(standard, extra, nil)
			if tc.want == "" {
				if err == nil || err.Error() != "systemPrompt supports text content blocks only" {
					t.Errorf("extension=%v input=%s got %q, %v", extension, tc.input, got, err)
				}
			} else if err != nil || got != tc.want {
				t.Errorf("extension=%v input=%s got %q, %v", extension, tc.input, got, err)
			}
		}
	}
}
