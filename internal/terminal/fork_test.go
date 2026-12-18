package terminal

import (
	"io"
	"strings"
	"testing"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/session"
	"gx/internal/syntax"
	"gx/internal/workspace"
)

func TestForkPickerSkipsChildMailAfterResume(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	s, err := session.Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { s.Close() }()
	// A user can paste a report verbatim; only the recorded author distinguishes it.
	report := (session.ChildTask{Agent: "reviewer"}).Report("completed", "ok").Message(true)
	for _, m := range []model.Message{
		{Role: "user", Content: report}, {Role: "assistant", Content: "first answer"},
		{Role: "user", ChildMail: true, Content: report}, {Role: "assistant", Content: "report received"},
		{Role: "user", ChildMail: true, Content: session.ChildMessageHeader + "message"},
	} {
		if err := s.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.InterruptTurn("", nil); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(model.Message{Role: "user", Content: "next prompt"}); err != nil {
		t.Fatal(err)
	}
	if err := s.InterruptTurn("", nil); err != nil {
		t.Fatal(err)
	}
	for _, reopen := range []bool{false, true} {
		if reopen {
			id := s.ID()
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			next, err := session.OpenID(root, repo, id)
			if err != nil {
				t.Fatal(err)
			}
			s = next
		}
		term := Terminal{Out: io.Discard, Agent: &agent.Agent{Session: s}}
		p := term.openForkPicker()
		if p == nil || len(p.items) != 2 || p.selected != 1 || p.items[1].text != "next prompt" {
			t.Fatalf("reopened=%v, picker=%+v", reopen, p)
		}
		fork, draft, err := s.ForkBefore(root, p.selected)
		if err != nil {
			t.Fatal(err)
		}
		messages := fork.Messages()
		fork.Close()
		if draft.Content != "next prompt" || len(messages) != 5 || !messages[2].ChildMail || !messages[4].ChildMail {
			t.Fatalf("wrong fork boundary: draft=%q, history=%v", draft.Content, messages)
		}
	}
}

func TestForkQuestionKeys(t *testing.T) {
	for _, tc := range []struct {
		ev              inputEvent
		bring, answered bool
	}{
		{inputEvent{key: '\r'}, true, true},
		{inputEvent{key: 'Y'}, true, true},
		{inputEvent{key: 'N'}, false, true},
		{inputEvent{key: 27}, false, true},
		{inputEvent{key: 4}, false, false},
		{inputEvent{key: '\n'}, false, false},
		{inputEvent{pasted: true, line: "y"}, false, false},
	} {
		if bring, answered := forkAnswer(tc.ev); bring != tc.bring || answered != tc.answered {
			t.Errorf("%+v: got %v, %v", tc.ev, bring, answered)
		}
	}
}

func TestForkPromptPreview(t *testing.T) {
	for _, tc := range []struct{ prompt, want string }{
		{"one two three four five six seven eight nine ten eleven twelve", "one two three\nfour five six\nseven eight…"},
		{"Line one\n\n  \t\nLine four", "Line one\nLine four"},
		{"a\nb\nc\n\n", "a\nb\nc"},
		{"a\nb\nc\n\nd", "a\nb\nc…"},
		{" \n\t", "(empty prompt)"},
		{"a\x1b[2J", "a�[2J"},
	} {
		if got := forkPromptPreview(tc.prompt, 14); got != tc.want {
			t.Errorf("%q: got %q, want %q", tc.prompt, got, tc.want)
		}
	}
}

func TestForkDraftComposerLimit(t *testing.T) {
	atLimit := strings.Repeat("é", pasteLimit/2)
	for _, suffix := range []string{"", "!"} {
		root, repo := t.TempDir(), t.TempDir()
		source, err := session.Open(root, repo, false)
		if err != nil {
			t.Fatal(err)
		}
		m := model.Message{Role: "user", Content: atLimit + suffix, Images: []model.Image{{ID: 1, Name: "sketch"}}}
		if err := source.Append(m); err != nil {
			t.Fatal(err)
		}
		if err := source.Append(model.Message{Role: "assistant", Content: "done"}); err != nil {
			t.Fatal(err)
		}
		term := Terminal{Out: io.Discard, Storage: root, Repo: repo, Agent: &agent.Agent{Session: source, Workspace: &workspace.Workspace{}}}
		draft, err := term.forkBefore(0, false)
		if err != nil {
			t.Fatal(err)
		}
		if term.Agent.Session.ID() == source.ID() {
			t.Fatal("fork did not switch sessions")
		}
		if suffix == "" && (draft.Content != m.Content || len(draft.Images) != 1) {
			t.Fatal("draft at the byte limit was not restored")
		}
		if suffix != "" && (draft.Content != "" || len(draft.Images) != 0) {
			t.Fatal("oversized draft restored")
		}
		if err := term.Agent.Session.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestForkPickerRowsReflowAndAlign(t *testing.T) {
	items := []pickerItem{{text: "one two three four five six seven eight nine ten eleven twelve"}, {text: "short\nsecond line"}}
	want := "  1  one two three\n     four five six\n     seven eight…\n\n  2  short\n     second line\n"
	if got := forkPickerRows(items, 20); got != want {
		t.Fatalf("width 20:\n%s", got)
	}
	if got := forkPickerRows(items, 100); !strings.Contains(got, "eleven twelve\n") {
		t.Fatalf("wide:\n%s", got)
	}
	for len(items) < 10 {
		items = append(items, pickerItem{text: "next"})
	}
	if got := forkPickerRows(items, 20); !strings.HasPrefix(got, "   1  ") || !strings.Contains(got, "  10  next\n") {
		t.Fatalf("unaligned rows:\n%s", got)
	}
}

// Adapted from fx/src/ui/footer/fork_menu_presentation.zig. See notices/fx-LICENSE.
func TestForkViewportTracksSelectionAtEdges(t *testing.T) {
	p := sessionPicker{label: "Fork", items: []pickerItem{{text: "first"}, {text: "second"}, {text: "third"}}}
	palette := syntax.Builtin(false)
	for _, step := range []struct {
		selected    int
		top, bottom string
	}{
		{2, "  2  second", "  3  third"}, {1, "  2  second", "  3  third"},
		{0, "  1  first", "  2  second"}, {1, "  1  first", "  2  second"},
	} {
		p.selected = step.selected
		rows := p.forkRows(40, 5, palette)
		if len(rows) != 5 || rows[1] != "" || rows[3] != "" || !strings.Contains(rows[2], step.top) || !strings.Contains(rows[4], step.bottom) {
			t.Fatalf("%d: %q", p.selected, rows)
		}
		if !strings.Contains(strings.Join(rows, ""), palette.Paint("selected_completion", []string{"  1  first", "  2  second", "  3  third"}[p.selected])) {
			t.Fatalf("selection %d: %q", p.selected, rows)
		}
	}
}

func TestForkViewportResizesAndKeepsQuestion(t *testing.T) {
	p := sessionPicker{label: "Fork", selected: 1, items: []pickerItem{{text: "a"}, {text: "界 first\nsecond\nthird\nfourth"}, {text: "end"}}}
	for _, width := range []int{40, 12, 4, 1, 80} {
		for h := 1; h <= 8; h++ {
			rows := p.forkRows(width, h, syntax.Palette{})
			if len(rows) > h || len(rows) == 0 {
				t.Fatalf("height %d: %q", h, rows)
			}
			for _, row := range rows {
				if blockWidth(row) > width || strings.Contains(row, "\x1b") {
					t.Fatalf("width %d: %q", width, row)
				}
			}
			if width >= 12 && !strings.Contains(strings.Join(rows, ""), "界") {
				t.Fatalf("lost selection: %q", rows)
			}
		}
	}
	p.forkQuestion = 2
	got := strings.Join(p.forkRows(48, 7, syntax.Palette{}), "\n")
	if !strings.Contains(got, "界 first") || !strings.Contains(got, "Bring 2 subagents into the fork?") || strings.Contains(got, "fourth") {
		t.Fatal(got)
	}
	if hint := p.forkHint(16); hint != "enter y  esc n" {
		t.Fatal(hint)
	}
}

func TestForkNarrowHintsAndPreview(t *testing.T) {
	p := sessionPicker{label: "Fork", items: []pickerItem{{text: "start\nsecond\nthird"}}}
	for width, want := range map[int]string{80: "↑↓ navigate     enter fork     esc close", 34: "↑↓ navigate  enter fork  esc close", 32: "↑↓ move  enter fork  esc", 21: "enter fork  esc close", 9: "enter esc"} {
		if got := p.forkHint(width); got != want {
			t.Errorf("width %d: %q", width, got)
		}
	}
	if got := p.forkRows(20, 4, syntax.Palette{})[0]; got != "Fork 1" {
		t.Fatalf("clipped subtitle: %q", got)
	}
	p.forkQuestion = 1
	rows := p.forkRows(48, 3, syntax.Palette{})
	if strings.Join(rows, "\n") != "Fork\nstart…\nBring 1 subagent into the fork?" {
		t.Fatalf("question: %q", rows)
	}
}
