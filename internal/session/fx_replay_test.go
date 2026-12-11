package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"gx/internal/model"
)

func TestFXGatewayReplayParts(t *testing.T) {
	var source fxReplay
	source.Source.Provider, source.Source.Model = "gateway", "writer"
	calls := []InspectCall{{ID: "first"}, {ID: "second"}}
	const content = "hi\n\n世界!"
	source.Parts = `[{"type":"text","offset":0,"length":2},{"type":"tool-call","toolCallId":"second","providerOptions":{"vertex":{"thoughtSignature":"bound"}}},{"type":"text","offset":4,"length":6}]`
	r, err := source.gateway(content, calls, 2)
	requireOK(t, err)
	var parts []struct {
		Type, Text      string
		Index           int
		ProviderOptions map[string]map[string]string
	}
	raw, err := json.Marshal(r.Parts)
	requireOK(t, err)
	requireOK(t, json.Unmarshal(raw, &parts))
	if r.Checkpoints != 2 || len(parts) != 4 || parts[0].Text != "hi" || parts[1].Type != "gx-local-call" || parts[1].Index != 1 || parts[1].ProviderOptions["vertex"]["thoughtSignature"] != "bound" || parts[2].Text != "世界" || parts[3].Text != "!" {
		t.Fatalf("parts: %s", raw)
	}
	for _, invalid := range []string{
		`[{"type":"text","offset":0,"length":5}]`,
		`[{"type":"text","offset":4,"length":6}]`,
		`[{"type":"text","offset":0,"length":9223372036854775807}]`,
		`[{"type":"tool-call","toolCallId":"missing"}]`,
		`[{"type":"tool-call","toolCallId":"first"},{"type":"tool-call","toolCallId":"first"}]`,
		`[{"type":"reasoning","text":"","providerOptions":{"x":null}}]`,
	} {
		source.Parts = invalid
		if _, err := source.gateway(content, calls, 0); !errors.Is(err, ErrInvalidSessionFormat) {
			t.Errorf("%s: %v", invalid, err)
		}
	}
}

func TestFXGeminiReplayRejectsDamagedSteps(t *testing.T) {
	var src fxReplay
	src.Source.Provider, src.Source.Model = "google", "gemini-4-hydrogen"
	for _, parts := range []string{
		`[]`, `{}`, `[{}]`, `[{"type":"thought","signature":null}]`,
		`[{"type":"thought","Signature":"x"}]`, `[{"type":"thinking","signature":"x"}]`,
		`[{"type":"thought","signature":"x","signature":"y"}]`,
		`[{"type":"thought","signature":"x","summary":null}]`,
		`[{"type":"thought","signature":"x","summary":[{"type":"text","text":12}]}]`,
		`[{"type":"thought","signature":"x","summary":[{"type":"text","text":"","extra":true}]}]`,
		`[{"type":"thought","signature":"x","summary":[],"extra":true}]`,
		`[{"type":"thought","signature":"\ud800"}]`, strings.Repeat(" ", 4<<20) + "[]",
	} {
		src.Parts = parts
		var reply model.Message
		if err := src.restore(&reply, nil, 0); !errors.Is(err, ErrInvalidSessionFormat) || reply.Gemini != nil {
			t.Errorf("accepted invalid replay of %d bytes: %v", len(parts), err)
		}
	}
}

func TestGeminiReplayAcrossCheckpoint(t *testing.T) {
	const original = "gemini-4-hydrogen"
	replay := &model.GeminiReplay{Model: original, Thoughts: []model.GeminiThought{{Signature: "signed"}}}
	history := []model.Message{{Role: "user", Content: "first"}, {Role: "assistant", Content: "one", Gemini: replay}, {Role: "user", Content: "second"}, {Role: "assistant", Content: "two", Gemini: replay}}
	for _, writer := range []string{original, "other-model"} {
		checkpoints := []Checkpoint{{Gateway: &model.GatewayReplay{Model: writer}, FX: &fxCheckpoint{keptTurns: 1}}}
		out := appendContext(nil, history, checkpoints)
		if len(out) != 4 || (out[1].Gemini != nil) != (writer == original) || !reflect.DeepEqual(out[3].Gemini, replay) || history[1].Gemini != replay {
			t.Fatalf("writer %s: %+v", writer, out)
		}
	}
}

func TestFXChatReplayFollowsItsExactToolBatch(t *testing.T) {
	var src fxReplay
	src.Source.Provider = "local:fx-v1:archive"
	src.Source.Model = "fixture"
	src.Parts = `{"reasoning_details":[{"signature":"sealed"}],"_tool_call_ids":["read:0","edit:1"]}`
	for _, tc := range []struct {
		calls []InspectCall
		match bool
	}{
		{[]InspectCall{{ID: "read:0"}, {ID: "edit:1"}}, true},
		{[]InspectCall{{ID: "read:0"}}, false},
		{[]InspectCall{{ID: "edit:1"}, {ID: "read:0"}}, false},
	} {
		var msg model.Message
		if err := src.restore(&msg, tc.calls, 3); err != nil || (msg.Chat != nil) != tc.match {
			t.Fatalf("%v: %+v, %v", tc.calls, msg.Chat, err)
		}
		if msg.Chat != nil && (msg.Chat.Checkpoints != 3 || !reflect.DeepEqual(msg.Chat.CallIDs, []string{"read:0", "edit:1"})) {
			t.Fatal(msg.Chat)
		}
	}
	for _, raw := range []string{
		`{"reasoning":"ok","role":"system","_tool_call_ids":[]}`,
		`{"reasoning":"ok","_tool_call_ids":["dup","dup"]}`,
		`[{"type":"thinking","thinking":"ok","signature":null}]`,
		`[{"type":"redacted_thinking","data":"sealed","extra":true}]`,
		`[{"type":"thinking","thinking":"v","signature":"sig"},{"type":"reasoning"}]`,
	} {
		src.Parts = raw
		if err := src.restore(&model.Message{}, nil, 0); !errors.Is(err, ErrInvalidSessionFormat) {
			t.Errorf("accepted %s: %v", raw, err)
		}
	}
}

func TestFXInterruptedAfterStandaloneReplies(t *testing.T) {
	var state snapshot
	var s Session
	err := s.replayLegacyTurns(&state, fxArtifacts{dir: t.TempDir()}, restoreFXImages, func(emit legacyEventSink) error {
		for i, event := range []struct{ kind, data string }{
			{"user", `{"text":"start"}`},
			{"assistant", `{"text":"first","standalone_response":true}`},
			{"assistant", `{"text":"second"}`},
			{"interrupted", `{"partial_text":"third, unfinished"}`},
		} {
			if err := emit(int64(i+1), event.kind, json.RawMessage(event.data)); err != nil {
				return err
			}
		}
		return nil
	})
	requireOK(t, err)
	if !state.Interrupted || len(state.Messages) != 3 {
		t.Fatalf("imported interrupted history: %+v", state.Messages)
	}
	first, second := state.Messages[1], state.Messages[2]
	if !first.StandaloneResponse || first.Content != "first" || !second.StandaloneResponse || second.Content != "second" || second.InterruptedReply != "third, unfinished" {
		t.Fatalf("imported assistant steps: %+v", state.Messages[1:])
	}
}

func TestFXRepeatedToolIDs(t *testing.T) {
	var state snapshot
	var s Session
	err := s.replayLegacyTurns(&state, fxArtifacts{}, restoreFXImages, func(emit legacyEventSink) error {
		send := func(kind, data string) error { return emit(1, kind, json.RawMessage(data)) }
		for _, step := range []struct{ id, body string }{{"same", "first"}, {"same", "second"}, {"gx_call_1", "third"}} {
			if err := send("user", `{"text":"test"}`); err != nil {
				return err
			}
			call := fmt.Sprintf(`{"call_id":%q,"tool_name":"shell","arguments_json":"{}"}`, step.id)
			for _, kind := range []string{"tool_running", "tool_call"} {
				if err := send(kind, call); err != nil {
					return err
				}
			}
			result := fmt.Sprintf(`{"call_id":%q,"tool_name":"shell","status":"success","artifact_ref":%q,"completeness":"complete","stored_bytes":%d,"Body":%q}`, step.id, ResultHandle(step.body), len(step.body), step.body)
			if err := send("legacy_recovery_result", result); err != nil {
				return err
			}
			if err := send("turn_completed", "{}"); err != nil {
				return err
			}
		}
		if err := send("user", `{"text":"interrupted"}`); err != nil {
			return err
		}
		if err := send("tool_running", `{"call_id":"same","tool_name":"shell","arguments_json":"{}"}`); err != nil {
			return err
		}
		return send("fx_resume_turn", "1")
	})
	requireOK(t, err)
	if len(state.Operations) != 4 {
		t.Fatal(state.Operations)
	}
	for i, id := range []string{"same", "gx_call_2", "gx_call_1", "gx_call_3"} {
		op := state.Operations[i]
		m := state.Messages[i*4+1]
		receipt := state.Messages[i*4+2]
		if op.Call.ID != id || m.Calls[0].ID != id || receipt.ToolCallID != id || receipt.Content != op.Result {
			t.Fatalf("step %d: %v %v %v", i, op.Call, m, receipt)
		}
		if (i == 1 || i == 3) && op.Call.TranscriptID() != "same" {
			t.Fatal(op.Call)
		}
	}
	if n, _ := state.verifiedTurns(); n != 3 {
		t.Fatalf("%d verified turns", n)
	}
	if state.Operations[3].Status != "uncertain" {
		t.Fatal(state.Operations[3])
	}
}
