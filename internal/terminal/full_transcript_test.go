package terminal

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/monitor"
	"gx/internal/session"
	"gx/internal/syntax"
)

func TestFullTranscriptCallOrderAndControlText(t *testing.T) {
	calls := []model.CallRecord{
		{Model: "failed-first", Purpose: "turn", Outcome: "failed", Failure: "unreadable", NextTry: 2},
		{Model: "retry", Purpose: "turn", Outcome: "completed", ShowedText: true, RecoveredOn: 2},
		{Model: "cancelled", Purpose: "turn", Outcome: "cancelled", AfterSteps: 1, ShowedText: true},
		{Model: "silent-summary", Purpose: "turn", Outcome: "completed", AfterSteps: 1, AfterSteering: 1},
		{Model: "final", Purpose: "turn", Outcome: "completed", AfterSteps: 1, AfterSteering: 1},
	}
	messages := []model.Message{
		{Role: "user", Content: "first", ModelCalls: calls},
		{Role: "assistant", Content: "Looking **now**.", Calls: []model.Call{{ID: "id", Name: "read_file", Arguments: "{}"}}},
		{Role: "tool", ToolCallID: "id", Content: "file\x1b[2J", InterruptedReply: "partial"},
		{Role: "steering", Content: "follow up"},
		{Role: model.SummaryRequestRole},
		{Role: "assistant", Content: "finished"},
	}
	entries := transcriptEntries(messages, []session.Operation{{Call: messages[1].Calls[0], Status: "completed"}})
	var rows []string
	for _, e := range entries {
		rows = append(rows, e.wrap(80, true)...)
	}
	text := strings.Join(rows, "\n")
	if strings.ContainsAny(text, "\x1b*") || strings.Contains(text, "[interrupted]") {
		t.Fatal(text)
	}
	for _, want := range []string{"user> first", "failed-first", "assistant> Looking now.", "retry ·", "[read_file] {}", "file�[2J", "assistant> partial", "cancelled ·", "steering> follow up", "silent-summary", "assistant> finished", "final ·"} {
		_, rest, ok := strings.Cut(text, want)
		if !ok {
			t.Fatalf("missing %q in %q", want, text)
		}
		text = rest
	}
}

func TestTranscriptViewportMatchesFullyWrappedHistory(t *testing.T) {
	p := transcriptPager{cache: make(map[int][]string), width: 20, follow: true, liveRows: []string{"streaming"}}
	var all []string
	for i := 0; i < 100; i++ {
		e := transcriptEntry{text: fmt.Sprintf("%d %s", i, strings.Repeat("word ", 1+i%12))}
		p.entries = append(p.entries, e)
		all = append(all, e.wrap(p.width, true)...)
	}
	all = append(all, p.liveRows...)
	const body = 7
	last := len(all) - body
	top := last
	for _, k := range []key{0, up, pageUp, home, up, pageDown, wheelDown, wheelUp, end, down, home} {
		switch k {
		case up, wheelUp:
			top -= 3
		case down, wheelDown:
			top += 3
		case pageUp:
			top -= body
		case pageDown:
			top += body
		case home:
			top = 0
		case end:
			top = last
		}
		top = min(last, max(0, top))
		if got := p.viewport(k, body); !slices.Equal(got, all[top:top+body]) || p.follow != (top == last) {
			t.Fatalf("key %v at row %d: got %q, want %q", k, top, got, all[top:top+body])
		}
	}
	if len(p.cache) >= len(p.entries)/2 {
		t.Fatalf("rendered %d entries for navigation near the two ends", len(p.cache))
	}
}

func TestCallLineDetails(t *testing.T) {
	input, output := int64(11396), int64(1650)
	for _, tc := range []struct {
		record model.CallRecord
		want   string
	}{
		{model.CallRecord{Outcome: "failed", Failure: "rate_limited", NextTry: 2, Provider: "gateway", Model: "openai/gpt", RetryAfter: 600}, "rate limited · retrying (try 2)\ngateway · gpt · server asked to wait 600 s · no gen ID returned"},
		{model.CallRecord{Outcome: "failed", Provider: "chat", Model: "x", GenerationID: "g"}, "Error · request failed\nchat · x · g"},
		{model.CallRecord{Model: "google/gemini", ElapsedMS: 38799, Input: &input, Output: &output, RecoveredOn: 3, GenerationID: "gen_01"}, "gemini · 38.7 s · in 11,396 · out 1,650 · recovered on try 3 · gen_01"},
		{model.CallRecord{Model: "x", ServedModel: "y", Outcome: "cancelled", ElapsedMS: 164000, Purpose: "compaction"}, "x via y · 2m 44s · no gen ID returned · cancelled (compaction)"},
		{model.CallRecord{Model: "x", ElapsedMS: 3780000}, "x · 1h 3m · no gen ID returned"},
	} {
		if got := callLine(tc.record, 0); got != tc.want {
			t.Errorf("got %q, want %q", got, tc.want)
		}
	}
	at := time.Date(2024, 1, 3, 0, 0, 3, 0, time.Local)
	record := model.CallRecord{AtMS: at.UnixMilli(), Model: "x"}
	for _, tc := range []struct {
		previous int64
		prefix   string
	}{
		{0, "00:00:03 ·"}, {at.Add(-time.Second).UnixMilli(), "00:00:03 ·"}, {at.Add(-time.Hour).UnixMilli(), "Jan 3 00:00:03 ·"},
	} {
		if got := callLine(record, tc.previous); !strings.HasPrefix(got, tc.prefix) {
			t.Errorf("got %q, want prefix %q", got, tc.prefix)
		}
	}
}

func TestFullTranscriptTurnTotals(t *testing.T) {
	for _, tc := range []struct {
		s    model.TurnSummary
		want string
	}{
		{model.TurnSummary{DurationMS: 130000, Input: 10000, Output: 5000}, "Turn · 2m 10s (↑10k ↓5k)"},
		{model.TurnSummary{DurationMS: 3600000}, "Turn · 1h 00m"},
		{model.TurnSummary{DurationMS: 59999, Input: 9, Output: 1299}, "Turn · 59s (↑9 ↓1.2k)"},
	} {
		if got := turnTotalLine(tc.s, 0); got != tc.want {
			t.Errorf("got %q want %q", got, tc.want)
		}
	}
}

func TestTranscriptThemesEachWrappedToolRow(t *testing.T) {
	palette, ok := syntax.ParsePalette([]byte(`{"colors":{"tool_stdout":"#112233","tool_stderr":"#445566"}}`), true)
	if !ok {
		t.Fatal("invalid fixture theme")
	}
	for _, tc := range []struct{ status, open string }{
		{"completed", "\x1b[38;2;17;34;51m"},
		{"failed", "\x1b[38;2;68;85;102m"},
	} {
		entries := transcriptEntries([]model.Message{{Role: "tool", ToolCallID: "a", Content: "a long result"}},
			[]session.Operation{{Call: model.Call{ID: "a", Name: "read_file"}, Status: tc.status}})
		p := transcriptPager{entries: entries, cache: make(map[int][]string), width: 8, color: true, palette: palette}
		rows := p.rowsAt(0)
		if len(rows) < 2 {
			t.Fatalf("expected wrapped rows, got %q", rows)
		}
		for _, row := range rows {
			if !strings.HasPrefix(row, tc.open) || !strings.HasSuffix(row, "\x1b[39m") {
				t.Errorf("%s row %q", tc.status, row)
			}
		}
	}
}

func TestToolResultColorsOnPrintAndRepaint(t *testing.T) {
	dark, light := syntax.Builtin(false), syntax.Off()
	var out strings.Builder
	term := Terminal{Out: &out, raw: true, themePalette: &dark}
	term.printToolResult("ok\n", false)
	term.printToolResult("one\n\x1b[2Jtwo\n", true)
	if got, want := out.String(), "\x1b[38;5;245mok\x1b[39m\r\n\x1b[38;5;252mone\x1b[39m\r\n\x1b[38;5;252m�[2Jtwo\x1b[39m\r\n"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}
	term.themePalette = &light
	if got := term.display.entries[1].render(8); got != "\x1b[31mone\x1b[39m\n\x1b[31m�[2Jtwo\x1b[39m\n" {
		t.Fatalf("repaint = %q", got)
	}
}

func TestFullTranscriptCancelledShell(t *testing.T) {
	call := model.Call{ID: "run", Name: "shell", Arguments: `{"command":"./z.sh"}`}
	messages := []model.Message{
		{Role: "assistant", Calls: []model.Call{call}},
		{Role: "tool", ToolCallID: call.ID, ToolFailed: true, Content: "context canceled"},
	}
	op := session.Operation{Call: call, Result: messages[1].Content, Status: "cancelled"}
	entries := transcriptEntries(messages, []session.Operation{op})
	if len(entries) != 1 || entries[0].text != "Cancelled ./z.sh" {
		t.Fatal(entries)
	}
	op.Status = "uncertain"
	entries = transcriptEntries(messages, []session.Operation{op})
	if len(entries) != 2 || !strings.Contains(entries[0].text, call.Arguments) || !strings.Contains(entries[1].text, "uncertain") {
		t.Fatal(entries)
	}
}

func TestMonitorTranscriptRetainsAuthorAndMultilineBody(t *testing.T) {
	frame := monitor.Header + `{"agent":"ci","source":"monitor","child_id":"shell-1","message":"build ok\nlint ok"}` + "\n"
	s := session.NewEphemeral(t.TempDir())
	if err := s.BeginTurn(model.Message{Role: "user", ChildMail: true, Content: frame}, "", false); err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	term := Terminal{Agent: &agent.Agent{Session: s}, Out: &out}
	term.transcript()
	if got := out.String(); !strings.HasPrefix(got, "from ci · build ok lint ok\n") {
		t.Fatalf("compact replay: %q", got)
	}
	for _, role := range []string{"user", "steering"} {
		m := model.Message{Role: role, ChildMail: true, Content: frame}
		rows := transcriptEntries([]model.Message{m}, nil)[0].wrap(80, true)
		if got := strings.Join(rows, "\n"); got != "from ci\nbuild ok\nlint ok" {
			t.Fatal(got)
		}
		m.ChildMail = false
		if entry := transcriptInputEntry(m); entry.text != frame || entry.userPrefix != role+"> " {
			t.Fatal(entry)
		}
	}
	for _, field := range []string{"agent", "outcome", "output", "message"} {
		m := model.Message{ChildMail: true, Content: monitor.Header + `{"` + field + `":[27,91,50,74]}`}
		if _, _, ok := monitorMessage(m); ok {
			t.Fatal(field)
		}
	}
}

func TestDelegatedTextDisplaysControlsWithoutBreakingLayout(t *testing.T) {
	const text = "Look 👩‍💻\n\t\x1b]2;title\a\u009b2J\r\x7f!"
	const want = "Look 👩‍💻\n\t" + `\x1b]2;title\x07\u{009b}2J\x0d\x7f!`
	for _, prompt := range []model.Message{
		{Role: "user", ParentAuthored: true, Content: text},
		{Role: "steering", ParentFeedbackID: "more", Content: text},
	} {
		if got := transcriptInputEntry(prompt).text; got != want {
			t.Fatalf("displayed %q, want %q", got, want)
		}
	}
}
