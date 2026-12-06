package terminal

import (
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/session"
	"gx/internal/syntax"
)

func TestQuestionTranscriptLayout(t *testing.T) {
	batch := []model.QuestionAnswer{
		{Question: "Which **way**?", Answer: "aaaa bbbb \ncccc"},
		{Question: "Ship `now`?", Answer: "日本語の改行"},
	}
	want := "  1) Which\n     way?\n     aaaa bbbb\n     cccc\n  2) Ship now?\n     日本語の\n     改行\n"
	if got := questionTranscript(batch, 14, false, syntax.Palette{}); got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	batch = []model.QuestionAnswer{{Question: "Choose **one**", Answer: "**literal**\x1b[2J"}}
	got := questionTranscript(batch, 80, true, syntax.Builtin(false))
	if !strings.Contains(got, "\x1b[1mone\x1b[0m") || !strings.Contains(got, "\x1b[2m**literal**") || strings.Contains(got, "\x1b[2J") {
		t.Fatalf("%q", got)
	}
}

func TestQuestionTranscriptUsesExecutedTool(t *testing.T) {
	s := session.NewEphemeral(t.TempDir())
	var out strings.Builder
	term := Terminal{Agent: &agent.Agent{Session: s}, Out: &out}
	const result = `[{"question":"Choose?","answer":"Yes"}]`
	for i, name := range []string{"ask_user_question", "read_file"} {
		call := model.Call{Name: name, ID: name}
		logged := call
		if i == 0 {
			logged.Name = "toolbox"
			logged.Arguments = `{"run":"ask_user_question","arguments":{}}`
		}
		if err := s.Append(model.Message{Role: "assistant", Calls: []model.Call{logged}}); err != nil {
			t.Fatal(err)
		}
		if err := s.Start(call, "approved"); err != nil {
			t.Fatal(err)
		}
		if err := s.Finish(call.ID, "completed", result, nil); err != nil {
			t.Fatal(err)
		}
	}
	term.transcript()
	text := out.String()
	if !strings.Contains(text, "  1) Choose?\n     Yes\n") || strings.Contains(text, "[toolbox]") || !strings.Contains(text, "[read_file]") || strings.Count(text, result) != 1 {
		t.Fatalf("%q", text)
	}
}
