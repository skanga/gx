package session

import (
	"encoding/json"
	"strings"

	"gx/internal/jsonwire"
)

// A valid non-object input keeps its recorded outcome. Only provider-executed
// calls may replay that input verbatim.
func savedToolArguments(raw string, providerExecuted bool) (arguments string, malformed bool) {
	if !jsonwire.Valid([]byte(raw)) || !jsonwire.ValidWithinDepth(raw, 256) {
		return "{}", true
	}
	if !providerExecuted && !strings.HasPrefix(strings.TrimLeft(raw, " \t\r\n"), "{") {
		return "{}", false
	}
	return raw, false
}

// Normalize the call and its matching result before either enters history.
func repairLegacyArguments(raw, name string, providerResult bool, result map[string]any) string {
	args, malformed := savedToolArguments(raw, providerResult || result["provider_native"] == true)
	if malformed {
		body := malformedSavedToolOutput(name)
		result["body"], result["artifact_ref"] = body, ResultHandle(body)
		result["preview"] = body
		if _, inline := result["inline_output"]; inline {
			result["inline_output"], result["preview"] = body, nil
		}
		if _, archived := result["original_output"]; archived {
			result["original_output"], result["original_preview"] = body, nil
		}
		result["stored_bytes"], result["output_bytes"] = len(body), len(body)
		result["status"], result["provider_native"], result["completeness"] = "failure", false, "complete"
	}
	return args
}

func malformedSavedToolOutput(tool string) string {
	name, _ := json.Marshal(tool)
	return `{"error":{"type":"tool_execution_failed","tool_name":` + string(name) + `,"message":"Tool arguments were not valid JSON.","suggestion":"Reissue the tool call with complete valid JSON arguments matching the tool schema."}}`
}

func (c *checkpointCall) UnmarshalJSON(data []byte) error {
	type plain checkpointCall
	var wire struct {
		plain
		Arguments *jsonwire.DurableText `json:"arguments_json"`
	}
	if json.Unmarshal(data, &wire) != nil || wire.Arguments == nil {
		return invalidCheckpoint
	}
	*c = checkpointCall(wire.plain)
	c.Arguments = string(*wire.Arguments)
	return nil
}

func (step checkpointStep) repairArguments() error {
	results := make(map[string]*checkpointResult, len(step.Results))
	for i := range step.Results {
		r := &step.Results[i]
		if results[r.ID] != nil || r.Output == nil || (r.Status != "success" && r.Status != "failure") || r.StoredBytes < 0 || r.OutputBytes < 0 || r.Review && (r.Native || r.Status != "failure") {
			return invalidCheckpoint
		}
		results[r.ID] = r
	}
	for i := range step.Calls {
		c := &step.Calls[i]
		r := results[c.ID]
		if r == nil || r.Name != c.Name {
			return invalidCheckpoint
		}
		delete(results, c.ID)
		args, malformed := savedToolArguments(c.Arguments, c.ProviderResult != nil || r.Native)
		c.Arguments = args
		if malformed {
			body := malformedSavedToolOutput(c.Name)
			r.Status, r.Output, r.Handle, r.Preview = "failure", &body, nil, nil
			r.StoredBytes, r.OutputBytes = len(body), len(body)
			r.Native, r.Truncated = false, false
		}
	}
	return nil
}
