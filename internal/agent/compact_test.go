package agent

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"gx/internal/model"
)

func TestCompactCancelRetryAndFork(t *testing.T) {
	a, root := newTestAgent(t, "ask")
	for _, p := range []string{"first", "second", "third"} {
		for _, m := range []model.Message{{Role: "user", Content: p}, {Role: "assistant", Content: "finished " + p}} {
			if err := a.Session.Append(m); err != nil {
				t.Fatal(err)
			}
		}
	}
	original := a.Session.Messages()
	ctx, cancel := context.WithCancel(context.Background())
	a.Provider = turnFunc(func(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error) {
		cancel()
		return model.Message{Role: "assistant", Content: "partial summary"}, nil
	})
	if err := a.Compact(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancel: %v", err)
	}
	if !reflect.DeepEqual(original, a.Session.ContextMessages()) {
		t.Fatal("interrupted compaction changed context")
	}
	a.Provider = turnFunc(func(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error) {
		return model.Message{Role: "assistant", Content: "saved notes"}, nil
	})
	for i := 0; i < 2; i++ {
		if err := a.Compact(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if !reflect.DeepEqual(original, a.Session.Messages()) {
		t.Fatal("compaction changed transcript")
	}
	for index := 0; index < 3; index++ {
		fork, _, err := a.Session.ForkBefore(root, index)
		if err != nil {
			t.Fatal(err)
		}
		history := fork.ContextMessages()
		if err := fork.Close(); err != nil {
			t.Fatal(err)
		}
		if len(history) != min(index, 1) {
			t.Fatalf("fork %d: %v", index, history)
		}
		if index > 0 && (!strings.Contains(history[0].Content, "saved notes") || !strings.Contains(history[0].Content, original[2*(index-1)].Content)) {
			t.Fatalf("wrong fork context: %v", history)
		}
		if index == 2 && (!strings.Contains(history[0].Content, "L1") || strings.Contains(history[0].Content, "finished first")) {
			t.Fatalf("older checkpoint was not folded: %v", history)
		}
	}
}

func TestSummaryOverflowRetriesSmallerExcerpts(t *testing.T) {
	a, _ := newTestAgent(t, "ask")
	for _, p := range []string{strings.Repeat("測試 ", 1000), "next"} {
		if err := a.Session.Append(model.Message{Role: "user", Content: p}); err != nil {
			t.Fatal(err)
		}
	}
	attempts, previous := 0, 0
	a.Provider = turnFunc(func(_ context.Context, m []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
		attempts++
		size := 0
		for _, msg := range m {
			size += len(msg.Content)
			if !utf8.ValidString(msg.Content) {
				t.Fatal("split character")
			}
		}
		if attempts > 1 && size >= previous {
			t.Fatalf("attempt %d grew to %d from %d", attempts, size, previous)
		}
		previous = size
		return model.Message{}, model.ErrContextOverflow
	})
	if err := a.Compact(context.Background()); !errors.Is(err, model.ErrContextOverflow) || attempts != 4 {
		t.Fatalf("attempts = %d, error = %v", attempts, err)
	}
	if !reflect.DeepEqual(a.Session.ContextMessages(), a.Session.Messages()) {
		t.Fatal("failed compaction changed context")
	}
}
