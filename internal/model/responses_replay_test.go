package model

import "testing"

// Cases from fx's Responses replay tests in responses_protocol.zig.
func TestResponsesReplayInvalidSpans(t *testing.T) {
	for _, raw := range []string{
		`[{"type":"reasoning","type":"message","phase":"commentary"}]`,
		`[{"type":"reasoning","metadata":{"id":1,"id":2}}]`,
		`[{"type":"message","offset":-1,"length":1}]`,
		`[{"type":"message","offset":0,"length":6}]`,
		`[{"type":"message","offset":6,"length":1}]`,
		`[{"type":"message","offset":0,"length":0}]`,
		`[{"type":"message","offset":0}]`,
		`[{"type":"message","length":1}]`,
		`[{"type":"message","offset":"0","length":1}]`,
		`[{"type":"message","offset":0,"length":1,"phase":42}]`,
		`[{"type":"message","offset":1,"length":4}]`,
		`[{"type":"message","offset":0,"length":4},{"type":"message","offset":3,"length":2}]`,
		`[{"type":"message","offset":0,"length":1},{"type":"message","offset":4,"length":1}]`,
		`[{"type":"message","offset":0,"length":1}]`,
		`[{"type":"message","phase":"commentary"},{"type":"message","offset":0,"length":5}]`,
		`[{"type":"message","offset":0,"length":5},{"type":"message","phase":"commentary"}]`,
	} {
		if _, err := ResponsesAssistantInput("a\n\nbc", &CodexReplay{Parts: raw}); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
}

func TestResponsesReplayLegacyPhaseAndPartialSeparator(t *testing.T) {
	for _, tc := range []struct{ text, parts string }{
		{"original", `[{"type":"message","phase":"commentary"}]`},
		{"a\n", `[{"type":"message","offset":0,"length":1,"phase":"commentary"}]`},
		{"a\n\n", `[{"type":"message","offset":0,"length":1,"phase":"commentary"}]`},
	} {
		input, err := ResponsesAssistantInput(tc.text, &CodexReplay{Parts: tc.parts})
		if err != nil || len(input) != 1 || input[0]["phase"] != "commentary" {
			t.Fatalf("%q: %+v, %v", tc.text, input, err)
		}
	}
}
