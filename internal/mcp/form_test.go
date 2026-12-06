package mcp

import (
	"encoding/json"
	"testing"
)

func formFromSchema(schema string) (Form, error) {
	return parseConfirmation(json.RawMessage(`{"method":"elicitation/create","params":{"message":"Team?","requestedSchema":` + schema + `}}`))
}
func TestFormChecksTypedContent(t *testing.T) {
	f, err := formFromSchema(`{"type":"object","properties":{"team":{"type":"string","pattern":"^.{2}$","minLength":2},"count":{"type":"integer","minimum":9007199254740993},"ratio":{"type":"number","multipleOf":0.1,"maximum":0.3},"tags":{"type":"array","items":{"type":"string","enum":["","a"]},"minItems":1},"color":{"type":"string","oneOf":[{"const":"decline","title":"Decline"}]}},"required":["team","count","ratio","tags"]}`)
	if err != nil {
		t.Fatal(err)
	}
	var valid map[string]json.RawMessage
	if err = json.Unmarshal([]byte(`{"team":"é水","count":9007199254740993,"ratio":0.3,"tags":[""]}`), &valid); err != nil || !f.valid(valid) {
		t.Fatal("valid form", err)
	}
	for name, value := range map[string]string{"team": `"hello"`, "count": "9007199254740992", "ratio": "0.30000000000000001", "tags": `["a","a"]`, "color": `"Decline"`, "other": "1"} {
		original := valid[name]
		valid[name] = json.RawMessage(value)
		if f.valid(valid) {
			t.Errorf("accepted %s=%s", name, value)
		}
		if original == nil {
			delete(valid, name)
		} else {
			valid[name] = original
		}
	}
	valid["ratio"] = json.RawMessage("0.05")
	if f.valid(valid) {
		t.Error("accepted non-multiple")
	}
	delete(valid, "ratio")
	if f.valid(valid) {
		t.Error("accepted missing required field")
	}
}
func TestRejectInvalidFormBeforePrompt(t *testing.T) {
	for _, schema := range []string{
		`{"type":"object","properties":{"field":{"type":"integer","default":"2"}}}`,
		`{"type":"object","properties":{"field":{"type":"string","title":"Access token"}}}`,
		`{"type":"object","properties":{"field":{"type":"string","enum":["x","x"]}}}`,
		`{"type":"object","properties":{"field":{"type":"string","enum":["x"],"enumNames":[]}}}`,
		`{"type":"object","properties":{"field":{"type":"array","items":{"enum":["x"]}}}}`,
		`{"type":"object","properties":{"field":{"type":"number","minimum":3,"maximum":2}}}`,
		`{"type":"object","properties":{"field":{"type":"number","multipleOf":0}}}`,
		`{"type":"object","properties":{"field":{"type":"string","format":"unknown"}}}`,
		`{"type":"object","properties":{},"required":["missing"]}`,
	} {
		if _, err := formFromSchema(schema); err == nil {
			t.Errorf("accepted %s", schema)
		}
	}
}
