package agent

import (
	"context"
	"errors"
	"testing"
	"time"

	"gx/internal/model"
	"gx/internal/session"
)

func TestTurnProgressAcrossRequests(t *testing.T) {
	// Reported input covers the entire provider context. The turn shows
	// only the user's prompt, while output accumulates across submissions.
	p := turnProgress{start: time.Now().Add(-3 * time.Hour), priorMS: 3000, compaction: time.Hour, input: model.TextTokens("split 你好 inside words")}
	var text model.TokenEstimator
	text.Add("sp")
	text.Add("lit text")
	n := int64(17)
	p.settle(model.Message{Usage: &model.Usage{Input: &n, Output: &n}}, text, 0, 0)
	p.settle(model.Message{Content: "split text", Calls: []model.Call{{Arguments: "abcdefgh"}}, Anthropic: &model.AnthropicReplay{Blocks: []model.ThinkingBlock{{Text: "thinking"}, {Text: "encrypted", Redacted: true}}}}, text, 0, 0)
	p.settle(model.Message{}, text, 0, 0) // interrupted after streaming two words
	s := p.summaryAt(p.start.Add(3 * time.Hour))
	if s.Input != 8 || s.Output != 27 || s.DurationMS != 7203000 {
		t.Fatalf("unexpected turn totals %+v", s)
	}
}

func TestSuspendedTurnResumesTokenProgress(t *testing.T) {
	a, store := newTestAgent(t, "ask")
	ctx, cancel := context.WithCancelCause(context.Background())
	defer cancel(nil)
	a.Provider = turnFunc(func(ctx context.Context, _ []model.Message, _ []model.Tool, emit func(string)) (model.Message, error) {
		emit("abcdefgh")
		cancel(ErrSessionClosing)
		return model.Message{}, ctx.Err()
	})
	if err := a.Run(ctx, "hello"); !errors.Is(err, context.Canceled) {
		t.Fatalf("suspend: %v", err)
	}
	id := a.Session.ID()
	if err := a.Session.Close(); err != nil {
		t.Fatal(err)
	}
	var err error
	a.Session, err = session.OpenID(store, a.Workspace.Root, id)
	if err != nil {
		t.Fatal(err)
	}
	if pending := a.Session.PendingTurnProgress(); pending.Input != 2 || pending.Output != 2 {
		t.Fatalf("pending progress: %+v", pending)
	}
	a.Provider = turnFunc(func(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error) {
		n := int64(123)
		return model.Message{Role: "assistant", Content: "done", Usage: &model.Usage{Output: &n}}, nil
	})
	if err = a.ResumeRequest(context.Background()); err != nil {
		t.Fatal(err)
	}
	messages := a.Session.Messages()
	s := messages[len(messages)-1].TurnSummary
	if s == nil || s.Input != 2 || s.Output != 125 {
		t.Fatalf("resumed totals: %+v", s)
	}
	for _, m := range a.Session.ContextMessages() {
		if m.TurnSummary != nil {
			t.Fatal("turn summary entered model context")
		}
	}
	if pending := a.Session.PendingTurnProgress(); pending != (model.TurnSummary{}) {
		t.Fatalf("completed turn still pending: %+v", pending)
	}
}
