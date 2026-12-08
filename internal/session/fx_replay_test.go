package session

import (
	"encoding/json"
	"errors"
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
