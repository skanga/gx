package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/session"
	"gx/internal/workspace"
)

type steeringProvider struct {
	calls            int
	started, release chan struct{}
	seen             []string
}

func (p *steeringProvider) Turn(ctx context.Context, history []model.Message, _ []model.Tool, emit func(string)) (model.Message, error) {
	p.calls++
	if p.calls == 1 {
		close(p.started)
		select {
		case <-ctx.Done():
			return model.Message{}, ctx.Err()
		case <-p.release:
		}
		emit("first answer")
		return model.Message{Role: "assistant", Content: "first answer"}, nil
	}
	for _, msg := range history {
		if msg.Role == "steering" || msg.Role == "user" {
			p.seen = append(p.seen, msg.Content)
		}
	}
	emit("revised answer")
	return model.Message{Role: "assistant", Content: "revised answer"}, nil
}

func TestEditorSteersRunningPrompt(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		name := "delivered"
		if cancel {
			name = "cancelled"
		}
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			ss, err := session.Open(t.TempDir(), root, false)
			if err != nil {
				t.Fatal(err)
			}
			defer ss.Close()
			w, err := workspace.Open(root, "")
			if err != nil {
				t.Fatal(err)
			}
			p := &steeringProvider{started: make(chan struct{}), release: make(chan struct{})}
			var wire bytes.Buffer
			s := server{opts: Options{Authenticate: func(context.Context) error { return nil }}, out: json.NewEncoder(&wire), active: &active{a: &agent.Agent{Session: ss, Workspace: w, Provider: p, Mode: "auto"}}}
			defer s.stopPrompt(nil)
			init, issue := s.dispatch(context.Background(), packet{Method: "initialize", Params: json.RawMessage(`{"protocolVersion":1}`)})
			if issue != nil || init.(object)["agentCapabilities"].(object)["_meta"].(object)["fx"].(object)["steering"] != true {
				t.Fatal(init, issue)
			}

			send := func(id, method string, params object) *rpcError {
				raw, e := json.Marshal(params)
				if e != nil {
					t.Fatal(e)
				}
				_, issue := s.dispatch(context.Background(), packet{ID: json.RawMessage(id), Method: method, Params: raw})
				return issue
			}
			prompt := func(id string, steer bool, texts ...string) *rpcError {
				var blocks []object
				for _, text := range texts {
					blocks = append(blocks, object{"type": "text", "text": text})
				}
				return send(id, "session/prompt", object{"sessionId": ss.ID(), "prompt": blocks, "_meta": object{"fx": object{"steer": steer}}})
			}
			if e := prompt("1", false, "initial"); e != nil {
				t.Fatal(e)
			}
			select {
			case <-p.started:
			case <-time.After(3 * time.Second):
				t.Fatal("no provider request")
			}
			if e := prompt("2", false, "busy"); e == nil || e.Code != -32600 {
				t.Fatal(e)
			}
			for _, params := range []object{
				{},
				{"sessionId": "stale"},
				{"sessionId": ss.ID(), "_meta": object{"fx": object{"steer": "true"}}},
				{"sessionId": ss.ID(), "_meta": object{"fx": object{"Steer": true}}, "prompt": []object{{"type": "text", "text": "ignore"}}},
			} {
				if e := send("2", "session/prompt", params); e == nil || e.Code != -32600 || e.Message != "Prompt already in progress" {
					t.Fatalf("%v: %v", params, e)
				}
			}
			meta := object{"fx": object{"steer": true}}
			if e := send("2", "session/prompt", object{"sessionID": ss.ID(), "_meta": meta}); e == nil || e.Message != "Missing sessionId" {
				t.Fatal(e)
			}
			for _, block := range []any{1, object{"Type": "text", "text": "ignore"}, object{"type": "text", "Text": "ignore"}, object{"type": "text", "text": 1}} {
				if e := send("2", "session/prompt", object{"sessionId": ss.ID(), "_meta": meta, "prompt": []any{block}}); e == nil || e.Code != -32602 || e.Message != "Steering prompts accept text content blocks only" {
					t.Fatal(block, e)
				}
			}
			if e := prompt("2", true, "/compact"); e == nil || e.Message != "Compaction cannot steer a running turn" {
				t.Fatal(e)
			}
			if e := prompt("2", true, "change", "direction"); e != nil {
				t.Fatal(e)
			}
			if e := prompt(`"withdraw"`, true, "withdraw this"); e != nil {
				t.Fatal(e)
			}
			send("", "$/cancel_request", object{"requestID": 1})
			send("", "session/cancel", object{"sessionID": ss.ID()})
			send("", "session/cancel", object{"sessionId": "stale"})
			if issue := send("99", "$/cancel_request", object{"requestId": 1}); issue == nil || issue.Code != -32600 {
				t.Fatal("request-shaped withdrawal affected the active prompt", issue)
			}
			send("", "$/cancel_request", object{"requestId": "withdraw"})
			if cancel {
				send("", "$/cancel_request", object{"requestId": 1})
			} else {
				close(p.release)
			}
			s.workers.Wait()
			out := wire.String()
			if !strings.Contains(out, `"steering":"dropped"`) {
				t.Fatal(out)
			}
			if cancel {
				if strings.Count(out, `"steering":"dropped"`) != 2 || strings.Contains(out, "user_message_chunk") {
					t.Fatal(out)
				}
			} else {
				if len(p.seen) == 0 || !strings.Contains(p.seen[len(p.seen)-1], "change\ndirection") {
					t.Fatal(p.seen)
				}
				replay, answer, main, joined := strings.Index(out, `"requestId":2`), strings.Index(out, "revised answer"), strings.Index(out, `"id":1`), strings.Index(out, `"id":2`)
				if replay < 0 || answer < replay || main < answer || joined < main || !strings.Contains(out, `"steering":"absorbed"`) {
					t.Fatal(out)
				}
				wire.Reset()
				if err := s.replay(ss); err != nil {
					t.Fatal(err)
				}
				if !strings.Contains(wire.String(), `"steering":{"requestId":null}`) {
					t.Fatal(wire.String())
				}
				msgs := ss.Messages()
				if len(msgs) != 3 || msgs[0].InterruptedReply != "first answer" || msgs[1].Role != "steering" {
					t.Fatal(msgs)
				}
			}
		})
	}
}

func TestEditorSteeringQueueLimits(t *testing.T) {
	packetFor := func(block any) packet {
		params, err := json.Marshal(object{"prompt": []any{block}})
		if err != nil {
			t.Fatal(err)
		}
		return packet{ID: json.RawMessage("1"), Params: params}
	}
	text := func(s string) packet { return packetFor(object{"type": "text", "text": s}) }
	q := new(editorSteering)
	for _, tc := range []struct {
		input   packet
		message string
	}{
		{packetFor(object{"type": "image", "data": "AA=="}), "Steering prompts accept text content blocks only"},
		{packetFor(object{"type": "text"}), "Steering prompts accept text content blocks only"},
		{text(""), "Steering prompt text cannot be empty"},
		{text(strings.Repeat("é", 32769)), "Steering prompt text exceeds the 64 KiB limit"},
	} {
		if issue := q.enqueue(tc.input); issue == nil || issue.Code != -32602 || issue.Message != tc.message {
			t.Fatal(issue)
		}
	}
	for _, size := range []int{1, 64 << 10} {
		ss, err := session.Open(t.TempDir(), t.TempDir(), false)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { ss.Close() })
		q := &editorSteering{saved: ss}
		item := text(strings.Repeat("x", size))
		count := min(64, (1<<20)/size)
		for range count {
			if issue := q.enqueue(item); issue != nil {
				t.Fatal(issue)
			}
		}
		if issue := q.enqueue(text("/compact")); issue == nil || issue.Code != -32600 || issue.Message != "Steering queue is full" {
			t.Fatal(issue)
		}
	}
}

func TestRecoverQueuedEditorInputsOnce(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	saved, err := session.Open(home, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	q := &editorSteering{saved: saved}
	for i, text := range []string{"first\nline", "second"} {
		params, err := json.Marshal(object{"prompt": []object{{"type": "text", "text": text}}})
		if err != nil {
			t.Fatal(err)
		}
		if issue := q.enqueue(packet{ID: json.RawMessage{byte('1' + i)}, Params: params}); issue != nil {
			t.Fatal(issue)
		}
	}
	id := saved.ID()
	saved.Close()
	for i := 0; i < 2; i++ {
		saved, err = session.OpenID(home, repo, id)
		if err != nil {
			t.Fatal(err)
		}
		var wire bytes.Buffer
		s := server{out: json.NewEncoder(&wire)}
		if err := s.reportUndelivered(saved); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			var frame struct {
				Params struct {
					Update struct {
						SessionUpdate string
						Content       struct{ Text string }
					}
				}
			}
			if err := json.Unmarshal(wire.Bytes(), &frame); err != nil {
				t.Fatal(err)
			}
			update := frame.Params.Update
			if update.SessionUpdate != "agent_message_chunk" || update.Content.Text != "2 prompts you sent before gx stopped were not delivered:\n\nfirst\nline\n\nsecond" {
				t.Fatal(update)
			}
		} else if wire.Len() != 0 {
			t.Fatal(wire.String())
		}
		if len(saved.Messages()) != 0 {
			t.Fatal(saved.Messages())
		}
		saved.Close()
	}
}

func TestSameRequestID(t *testing.T) {
	for _, tc := range []struct {
		a, b  string
		match bool
	}{
		{"0", "-0", true}, {"0", `"0"`, false}, {`"hi"`, `"h\u0069"`, true},
		{"null", "null", true}, {"", "null", false}, {"", "", false}, {"1", "1.0", false},
	} {
		if sameRequestID(json.RawMessage(tc.a), json.RawMessage(tc.b)) != tc.match {
			t.Errorf("IDs %s and %s, want match %v", tc.a, tc.b, tc.match)
		}
	}
}

func TestDeferredSteeringInterrupt(t *testing.T) {
	for _, action := range []string{"accepted", "withdrawn", "cancelled"} {
		t.Run(action, func(t *testing.T) {
			saved := session.NewEphemeral(t.TempDir())
			defer saved.Close()
			q := &editorSteering{saved: saved, turnID: "turn"}
			ctx, finish := q.beginReply(context.Background())
			defer finish()
			if issue := q.add(steer{inputID: "pending", text: "change course", deferInterrupt: true}); issue != nil {
				t.Fatal(issue)
			}
			q.interruptPending("other")
			if ctx.Err() != nil {
				t.Fatal("interrupted before acknowledgement")
			}
			switch action {
			case "withdrawn":
				if _, issue := q.withdraw("pending"); issue != nil {
					t.Fatal(issue)
				}
			case "cancelled":
				if _, _, issue := q.finish(false); issue != nil {
					t.Fatal(issue)
				}
			}
			q.interruptPending("pending")
			if (context.Cause(ctx) == session.ErrSteered) != (action == "accepted") {
				t.Fatal(context.Cause(ctx))
			}
		})
	}
}
