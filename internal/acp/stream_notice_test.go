package acp

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"gx/internal/model"
)

type recoveringStream struct{ attempt int }

func (p *recoveringStream) Turn(_ context.Context, _ []model.Message, _ []model.Tool, emit func(string)) (model.Message, error) {
	p.attempt++
	switch p.attempt {
	case 1:
		reason := "UNEXPECTED_TOOL_CALL"
		return model.Message{Role: "assistant", OtherFinish: &reason}, nil
	case 2:
		emit("partial")
		return model.Message{}, &model.RetryFailure{Cause: "dropped", Label: "Connection lost", After: time.Millisecond, Err: errors.New("incomplete")}
	}
	emit("**fixed")
	emit("**")
	return model.Message{Role: "assistant", Content: "**fixed**"}, nil
}

func TestEditorStreamsRecoveryNotices(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	const notice = "The model stopped without a reply (provider reason: UNEXPECTED_TOOL_CALL). Asking it to continue."
	for _, native := range []bool{false, true} {
		root := t.TempDir()
		write, read, _ := observerTestEditor(t, root, t.TempDir(), "ask", &recoveringStream{})
		caps := object{}
		if native {
			caps["session"] = object{"notices": object{}}
		}
		write(object{"id": "init", "method": "initialize", "params": object{"protocolVersion": 1, "clientCapabilities": caps}})
		if m := read(); m["error"] != nil {
			t.Fatal(m)
		}
		write(object{"id": "new", "method": "session/new", "params": object{"cwd": root}})
		id := read()["result"].(object)["sessionId"]
		read()
		write(object{"id": "prompt", "method": "session/prompt", "params": object{"sessionId": id, "prompt": []object{{"type": "text", "text": "fix"}}}})
		var chunks, ids, notices []string
		for {
			m := read()
			if m["id"] == "prompt" {
				if m["error"] != nil || m["result"].(object)["stopReason"] != "end_turn" {
					t.Fatal(m)
				}
				break
			}
			if m["method"] != "session/update" {
				continue
			}
			u := m["params"].(object)["update"].(object)
			switch u["sessionUpdate"] {
			case "notice":
				if u["severity"] != "info" {
					t.Fatal(u)
				}
				notices = append(notices, u["title"].(string))
			case "agent_message_chunk":
				chunks = append(chunks, u["content"].(object)["text"].(string))
				ids = append(ids, u["messageId"].(string))
			}
		}
		const restart = "↻ Restarted the answer"
		wantNotices := []string{notice, restart}
		wantChunks := []string{"partial", "**fixed", "**"}
		if !native {
			wantNotices = nil
			wantChunks = []string{notice, "\n", "\npartial", "\n\n" + restart + "\n\n", "**fixed", "**"}
		}
		if !slices.Equal(notices, wantNotices) || !slices.Equal(chunks, wantChunks) {
			t.Fatalf("native %v: notices %q, chunks %q", native, notices, chunks)
		}
		for i := 1; i < len(ids); i++ {
			sameMessage := i == len(ids)-1 || (!native && i == 1)
			if (ids[i] == ids[i-1]) != sameMessage {
				t.Fatalf("native %v: unexpected message grouping %v", native, ids)
			}
		}
	}
}
