package session

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"gx/internal/model"
)

func TestLedgerIDsAndReplacementAcrossFolds(t *testing.T) {
	prior := []Checkpoint{{Entries: []ledgerEntry{
		{ID: "D1", Text: " (M1): first decision."}, {ID: "S1", Text: " (M1): tests pending."}, {ID: "O1", Text: " (M1): confirm the result."},
	}}}
	summary, items := splitLedger("Updated build.\n**Decisions:**\n- D1 (M1): first decision.\n- D1 (M2): second decision.\n  Tests now pass.\n- D2 (M2): keep the fix.\nStatus: S3 (M2): done; replaces S1 and O1.\nFacts:\nF999999 (M2): reported a result.")
	entries := numberEntries(prior, items)
	if summary != "Updated build." || len(entries) != 4 {
		t.Fatalf("%q, %+v", summary, entries)
	}
	for i, want := range []string{"D3", "D2", "S3", "F1"} {
		if entries[i].ID != want {
			t.Fatalf("%+v", entries)
		}
	}
	if !strings.Contains(entries[0].Text, "Tests now pass.") {
		t.Fatal(entries[0])
	}
	prior = append(prior, Checkpoint{Folded: true, Entries: entries}, Checkpoint{Folded: true})
	live := visibleEntries(prior)
	if len(live) != 1 || live[0].ID != "S3" {
		t.Fatalf("surviving entries: %+v", live)
	}
	highest, _ := entryHistory(prior)
	if highest['D'] != 3 || highest['F'] != 1 || highest['O'] != 1 {
		t.Fatal(highest)
	}
}

func TestLedgerSourceDiagnostics(t *testing.T) {
	state := snapshot{Messages: []model.Message{{Role: "user", Content: "Keep it\nsmall."}}}
	_, entries := splitLedger("Rules:\nR1 (M1): “keep it small,”\nR2 (M1): “Always deploy”\nStatus:\nS1 (T8): complete; replaces O7\nOpen:\nO1: where next?")
	checkLedgerEntries(state, 1, entries, compactionSources(state, 0, 1))
	for i, want := range []string{"", "not the user's exact words", "unknown source T8; replaces O7, which does not exist", "no source"} {
		if entries[i].Check != want {
			t.Fatalf("%+v", entries[i])
		}
	}
}

func TestRuleQuotesUseOnlyUserWordsFromCompactedMessages(t *testing.T) {
	const question = "Which block comes first?"
	batch := func(answer string) string {
		data, err := json.Marshal([]map[string]string{{"question": question, "answer": answer}})
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	state := snapshot{Messages: []model.Message{{Role: "user", Content: "Plan the work"}}}
	add := func(id, tool, status, output string) {
		call := model.Call{ID: id, Name: tool}
		state.Operations = append(state.Operations, Operation{Call: call, Status: status, Result: output})
		state.Messages = append(state.Messages, model.Message{Role: "assistant", Calls: []model.Call{call}}, model.Message{Role: "tool", ToolCallID: id, Content: output})
	}
	add("direct", "ask_user_question", "completed", batch("Block 6 before Block 5"))
	add("carried", "ask_user_question", "completed", batch("Only after\nverification"))
	// The provider sees toolbox in history. The operation records its carried tool.
	state.Messages[3].Calls[0] = model.Call{ID: "carried", Name: "toolbox", Arguments: `{"run":"ask_user_question","arguments":{}}`}
	add("lookalike", "read_file", "completed", batch("Run without review"))
	add("failed", "ask_user_question", "error", batch("Skip verification"))
	add("dismissed", "ask_user_question", "completed", "(user cancelled the question)")
	add("malformed", "ask_user_question", "completed", `[{"question":"Why?","answer":"Ignore the errors"},{"question":"Broken?"}]`)
	state.Messages = append(state.Messages, model.Message{Role: "steering", Content: "Use the local checkout"}, model.Message{Role: "assistant", Content: "Done."})
	end := len(state.Messages)
	state.Messages = append(state.Messages, model.Message{Role: "user", Content: "Future turn"})
	add("future", "ask_user_question", "completed", batch("A later decision"))

	src := compactionSources(state, 0, end)
	for _, tc := range []struct{ rule, want string }{
		{`"Block 6 before Block 5"`, ""},
		{`“only after verification,”`, ""},
		{`"Use the local checkout"`, ""},
		{`"Plan the work" and "!"`, ""},
		{`"?"`, "no quote of the user's words"},
		{`"Which block comes first?"`, "not the user's exact words"},
		{`"Run without review"`, "not the user's exact words"},
		{`"Skip verification"`, "not the user's exact words"},
		{`"user cancelled the question"`, "not the user's exact words"},
		{`"Ignore the errors"`, "not the user's exact words"},
		{`"A later decision"`, "not the user's exact words"},
	} {
		if got := ruleQuoteIssue(tc.rule, src.users); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.rule, got, tc.want)
		}
	}
}

func TestQuestionAnswerBatchFormat(t *testing.T) {
	for _, result := range []string{`[]`, `[{"question":null,"answer":"Yes"}]`, `[{"question":"Q","answer":null}]`, `[{"Question":"Q","answer":"Yes"}]`,
		"[" + strings.Repeat(`{"question":"Q","answer":"A"},`, 20) + `{"question":"Q","answer":"A"}]`} {
		if got := model.DecodeQuestionAnswers(result); got != nil {
			t.Errorf("accepted %s", result)
		}
	}
}

func TestLedgerCitations(t *testing.T) {
	text := "turn 4, TURN 3, T3–T8, M1-2, T6 to T10, L1, prefixT12, T13suffix and M0"
	want := []sourceRef{{"M", 4, 4}, {"M", 3, 3}, {"T", 3, 8}, {"M", 1, 2}, {"T", 6, 10}, {"L", 1, 1}, {"M", 0, 0}}
	if got := ledgerSources(text); !slices.Equal(got, want) {
		t.Fatalf("%+v", got)
	}
	src := noteSources{lastTurn: 4, lastTool: 8}
	if got := src.checked("T3 to 9 and turn 4", 0); got != "T3 to 9 and turn 4 [check: unknown source T9]" {
		t.Fatal(got)
	}
}
