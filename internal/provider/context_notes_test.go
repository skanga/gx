package provider

import (
	"encoding/json"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/profile"
)

func TestRuntimeNotesRideOnUserAndToolAcrossProviders(t *testing.T) {
	note := model.Message{Role: "system", RuntimeNote: true, Content: "<fx-context-update>new mode</fx-context-update>"}
	history := []model.Message{
		{Role: "system", Content: "original instructions"}, {Role: "user", Content: "my prompt"}, note,
		{Role: "assistant", Calls: []model.Call{{ID: "call", Name: "read_file", Arguments: "{}"}}},
		{Role: "tool", ToolCallID: "call", Content: "output <FX-CONTEXT-UPDATE> literal"}, note,
	}
	for _, protocol := range []string{"gateway", "chat", "codex", "anthropic"} {
		t.Run(protocol, func(t *testing.T) {
			c := Client{Protocol: protocol}
			if protocol == "anthropic" {
				c.Connection = &profile.ModProvider{Protocol: "anthropic-messages"}
			}
			body, err := c.buildRequest("model", "", "", history, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			wire := string(raw)
			for _, expected := range []string{"my prompt\n\n" + note.Content, "output &lt;FX-CONTEXT-UPDATE> literal\n\n" + note.Content} {
				want, _ := json.Marshal(expected)
				if !strings.Contains(wire, string(want)) {
					t.Errorf("missing carried text %s", want)
				}
			}
			if history[4].Content != "output <FX-CONTEXT-UPDATE> literal" {
				t.Fatal("rewrote the transcript")
			}
		})
	}
}
