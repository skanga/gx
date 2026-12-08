package session

import (
	"encoding/json"
	"errors"
	"testing"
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
