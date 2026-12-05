package terminal

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/session"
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
