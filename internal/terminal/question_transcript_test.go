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

func TestQuestionDescriptionColumns(t *testing.T) {
	for _, tc := range []struct{ width, column int }{{96, 37}, {72, 37}, {71, 29}, {52, 29}, {51, 6}, {28, 6}} {
		rows := questionOptionRows(1, "日本語", "Use **this** route", tc.width, true, false, syntax.Palette{})
		offset := 0
		if tc.width < 52 {
			offset = 1
		}
		r := rows[offset]
		if r.description != "Use this route" || blockWidth(r.label)+r.gap != tc.column {
			t.Errorf("%d columns: %+v", tc.width, rows)
		}
	}
}

func TestQuestionWindowRetainsFocusAcrossTerminalSizes(t *testing.T) {
	starts := []int{0, 2, 4, 8, 9, 15}
	body := []string{"Alpha", "a", "Bravo", "b", "Charlie", "c", "c", "c", "Delta", "Echo", "e", "e", "e", "e", "e", "Other", "Answer"}
	for height := 1; height <= 20; height++ {
		for i, start := range starts {
			end := len(body)
			if i+1 < len(starts) {
				end = starts[i+1]
			} else {
				start = end - 1
			}
			rows, cursor := questionWindow([]string{"Question one", "Question two"}, body, starts, start, end, 40, height, syntax.Palette{})
			if len(rows) > height || cursor < 0 || cursor >= len(rows) || rows[cursor] != body[start] {
				t.Fatalf("height %d, focus %d, cursor %d: %v", height, start, cursor, rows)
			}
			if height > 1 && !strings.HasPrefix(rows[0], "Question one") {
				t.Fatalf("lost heading: %q", rows)
			}
		}
	}
}

func TestFullTranscriptQuestionRows(t *testing.T) {
	const result = `[{"question":"Choose?","answer":"Yes"}]`
	for _, tc := range []struct{ status, content, want string }{
		{"completed", result, "  1) Choose?\n     Yes"},
		{"completed", model.QuestionCancelled, "▪ Cancelled"},
		{"cancelled", "context canceled", "▪ Cancelled"},
	} {
		for _, call := range []model.Call{{ID: "q", Name: "ask_user_question"}, {ID: "q", Name: "toolbox", Arguments: `{"run":"ask_user_question","arguments":{}}`}} {
			messages := []model.Message{{Role: "assistant", Calls: []model.Call{call}}, {Role: "tool", ToolCallID: call.ID, Content: tc.content}}
			ops := []session.Operation{{Call: call, Status: tc.status, Result: tc.content}}
			entries := transcriptEntries(messages, ops)
			if len(entries) != 1 || strings.Join(entries[0].wrap(80, true), "\n") != tc.want {
				t.Fatalf("%s %s: %+v", call.Name, tc.status, entries)
			}
			ops[0].Call.Name = "read_file"
			if rows := transcriptEntries(messages, ops); len(rows) != 2 || !strings.Contains(rows[1].text, tc.content) {
				t.Fatal(rows)
			}
		}
	}
}

func TestQuestionAnswerWrapAndResize(t *testing.T) {
	var d composer
	d.set("abc界e\u0301x")
	lines, row, col := questionAnswerRows(&d, 12, 4, syntax.Palette{})
	if strings.Join(lines, "\n") != "Answer: abc\n        界e\u0301x" || row != 1 || col != 12 {
		t.Fatalf("wrapped %q at %d,%d", lines, row, col)
	}
	lines, row, col = questionAnswerRows(&d, 20, 4, syntax.Palette{})
	if len(lines) != 1 || row != 0 || col != 15 {
		t.Fatalf("resized %q at %d,%d", lines, row, col)
	}
	d.set(strings.Repeat("a", 400))
	d.cursor = 201
	lines, row, col = questionAnswerRows(&d, 12, 3, syntax.Palette{})
	if len(lines) != 7 || row != 3 || col != 9 {
		t.Fatalf("window %q at %d,%d", lines, row, col)
	}
}

func TestQuestionAnswerHints(t *testing.T) {
	if got := questionHint(72, 0, 1, 3, true); got != "↑↓ cursor · shift+↑↓ options · enter answer · esc cancel" {
		t.Fatal(got)
	}
	if got := questionHint(32, 0, 2, 3, true); !strings.HasPrefix(got, "enter answer · esc cancel") || !strings.HasSuffix(got, "1/2") {
		t.Fatal(got)
	}
}
