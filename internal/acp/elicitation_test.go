package acp

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"testing"
	"time"

	"gx/internal/mcp"
)

func TestCancelledEditorFormWithdrawsRequest(t *testing.T) {
	reader, writer := io.Pipe()
	defer reader.Close()
	defer writer.Close()
	s := &server{out: json.NewEncoder(writer)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := s.editorElicitation("session")(ctx, "fixture", mcp.Form{RequestedSchema: json.RawMessage(`{"type":"object","properties":{}}`)})
		done <- err
	}()
	decoder := json.NewDecoder(reader)
	var request, withdrawal struct {
		Method string
		ID     int
		Params struct{ RequestID int }
	}
	if err := decoder.Decode(&request); err != nil || request.Method != "elicitation/create" {
		t.Fatal(request, err)
	}
	cancel()
	if err := decoder.Decode(&withdrawal); err != nil || withdrawal.Method != "$/cancel_request" || withdrawal.Params.RequestID != request.ID {
		t.Fatal(withdrawal, err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("editor form still pending after cancellation")
	}
	s.pending.Range(func(key, _ any) bool { t.Errorf("stale pending request %v", key); return true })
}

func TestEditorFormAnswer(t *testing.T) {
	for _, body := range []string{`{"action":"decline","content":"ignored"}`, `{"action":"cancel","content":{"ignored":true}}`} {
		answer, err := parseEditorAnswer(json.RawMessage(body), false)
		if err != nil || answer.Content != nil {
			t.Fatalf("answer %v, error %v", answer, err)
		}
	}
	for _, body := range []string{`{"Action":"decline"}`, `{"action":"yes"}`, `{"action":"accept","content":null}`} {
		if _, err := parseEditorAnswer(json.RawMessage(body), false); err == nil {
			t.Errorf("accepted %s", body)
		}
	}
}
