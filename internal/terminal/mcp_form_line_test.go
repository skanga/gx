package terminal

import (
	"bufio"
	"context"
	"io"
	"strings"
	"testing"

	"gx/internal/mcp"
)

func TestLineFormLiteralAndMenuAnswers(t *testing.T) {
	form := mcp.Form{Message: "Pick values", Fields: []mcp.FormField{
		{Name: "word", Kind: "string", Required: true}, {Name: "number", Kind: "integer", Required: true},
		{Name: "note", Kind: "string"},
	}}
	for _, test := range []struct{ input, action string }{
		{"Decline\n2\nSkip\nSubmit\n", "accept"},
		{"Cancel\n1\nSkip\nCancel\n", "cancel"},
		{"Cancel\n1\nSkip\nDecline\n", "decline"},
		{"value\n", "cancel"},
	} {
		confirm := LineFormConfirmation(bufio.NewReader(strings.NewReader(test.input)), io.Discard, func() {})
		answer, err := confirm(context.Background(), "fixture", form)
		if err != nil || answer.Action != test.action {
			t.Fatalf("%q: %+v %v", test.input, answer, err)
		}
		if answer.Action == "accept" && (len(answer.Content) != 2 || string(answer.Content["word"]) != `"Decline"` || string(answer.Content["number"]) != "2") {
			t.Fatalf("typed content: %s", answer.Content)
		}
	}
}
