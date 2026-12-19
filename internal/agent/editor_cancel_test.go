package agent

import (
	"context"
	"errors"
	"testing"

	"gx/internal/model"
	"gx/internal/session"
)

func TestEditorImmediateCancelPreservesFirstPrompt(t *testing.T) {
	a, store := newTestAgent(t, "ask")
	a.Profile, a.HookSurface = store, "acp"
	a.DiscardUnansweredPrompt = true
	a.Provider = turnFunc(func(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error) {
		t.Error("cancelled prompt reached provider")
		return model.Message{}, context.Canceled
	})
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(ErrEditorPromptCancelled)
	const prompt = "fix the failing test"
	if err := a.Run(ctx, prompt); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	id := a.Session.ID()
	a.Session.Close()
	saved, err := session.OpenID(store, a.Workspace.Root, id)
	if err != nil {
		t.Fatal(err)
	}
	defer saved.Close()
	messages := saved.Messages()
	if saved.CurrentTitle() != prompt || len(messages) != 1 || messages[0].Role != "user" || messages[0].Content != prompt || messages[0].TurnSummary == nil || saved.HasPendingTurn() {
		t.Fatalf("reopened title %q, messages %+v, pending %v", saved.CurrentTitle(), messages, saved.HasPendingTurn())
	}
}
