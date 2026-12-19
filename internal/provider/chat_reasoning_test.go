package provider

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"gx/internal/model"
)

func TestChatReasoningProjection(t *testing.T) {
	frame := func(delta string) string { return fmt.Sprintf(`{"choices":[{"delta":%s}]}`, delta) }
	read := func(ds ...string) (model.Message, error) {
		frames := []string{}
		for _, d := range ds {
			frames = append(frames, frame(d))
		}
		return readStream(strings.NewReader(events(append(frames, chatStop)...)), false, nil)
	}
	for _, bad := range []string{`{"reasoning":{}}`, `{"reasoning_content":1}`, `{"reasoning_details":[null]}`, `{"reasoning_details":[{"x":1,"x":2}]}`} {
		if _, err := read(bad); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	msg, err := read(`{"reasoning":null,"reasoning_content":"","reasoning_details":[]}`, `{"reasoning_details":null}`)
	if err != nil || msg.Chat == nil {
		t.Fatal(msg, err)
	}
	msg.Chat.Binding, msg.Chat.Model = "binding", "model"
	for _, tc := range []struct {
		binding, name string
		size          int
	}{{"binding", "model", 1}, {"other", "model", 0}, {"binding", "other", 0}} {
		body, err := (&Client{Protocol: "chat"}).requestBody(tc.name, tc.binding, []model.Message{msg}, nil)
		if err != nil {
			t.Fatal(err)
		}
		items := body["messages"].([]object)
		if len(items) != tc.size {
			t.Fatal(items)
		}
		if len(items) > 0 {
			for k, v := range map[string]string{"reasoning": "null", "reasoning_content": `""`, "reasoning_details": "[]"} {
				if string(items[0][k].(json.RawMessage)) != v {
					t.Fatal(items)
				}
			}
		}
	}
	msg.Calls = []model.Call{{ID: "different", Name: "read_file", Arguments: "{}"}}
	body, err := (&Client{Protocol: "chat"}).requestBody("model", "binding", []model.Message{msg}, nil)
	if err != nil {
		t.Fatal(err)
	}
	items := body["messages"].([]object)
	if len(items) != 1 || items[0]["reasoning"] != nil {
		t.Fatal(items)
	}
	var r chatReasoning
	r.size = maxChatReplay - 2
	if err := r.accept([3]json.RawMessage{json.RawMessage(`"a"`)}); err == nil {
		t.Fatal("accepted oversized fragment")
	}
}

func TestChatRejectsMalformedSavedReasoning(t *testing.T) {
	for _, parts := range []string{`{}`, `{"reasoning":null,"_tool_call_ids":null}`, `{"role":"system","_tool_call_ids":[]}`,
		`{"reasoning":[],"_tool_call_ids":[]}`, `{"reasoning":null,"reasoning":null,"_tool_call_ids":[]}`,
		`{"reasoning_details":[null],"_tool_call_ids":[]}`, `{"reasoning":"text","_tool_call_ids":["orphan"]}`} {
		m := model.Message{Role: "assistant", Chat: &model.ChatReplay{Parts: parts, Binding: "b", Model: "m"}}
		if _, err := (&Client{Protocol: "chat"}).requestBody("m", "b", []model.Message{m}, nil); err == nil {
			t.Fatal("accepted", parts)
		}
	}
}
