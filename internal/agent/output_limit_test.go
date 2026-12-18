package agent

import (
	"context"
	"errors"
	"testing"

	"gx/internal/model"
)

func TestOutputLimitAfterHostedToolStopsImmediately(t *testing.T) {
	a, _ := newTestAgent(t, "ask")
	attempts := 0
	a.Provider = turnFunc(func(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error) {
		attempts++
		return model.Message{Role: "assistant", Calls: []model.Call{toolCall("pending", "read_file", map[string]string{"path": "sample"})}, OutputCut: &model.OutputCut{ProviderExecuted: true}}, model.ErrOutputLimit
	})
	if err := a.Run(context.Background(), "look up the package"); !errors.Is(err, model.ErrOutputLimit) || attempts != 1 {
		t.Fatal(attempts, err)
	}
	messages := a.Session.Messages()
	last := messages[len(messages)-1]
	if len(last.Calls) != 0 || last.OutputCut != nil || last.TurnSummary == nil || !last.TurnSummary.Failed || last.Content == "" {
		t.Fatal(last)
	}
}
