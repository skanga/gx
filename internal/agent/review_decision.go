package agent

import (
	"encoding/json"
	"unicode/utf8"

	"gx/internal/jsonwire"
	"gx/internal/model"
)

var reviewDecisionTool = model.Tool{
	Name:        "permission_decision",
	Description: "Return bounded safety advice for one exact gx action.",
	Parameters: map[string]any{
		"type": "object",
		"properties": map[string]any{
			"decision":  map[string]any{"type": "string", "enum": []string{"clear", "caution"}},
			"category":  map[string]any{"type": "string", "enum": []string{"prompt_injection", "system_harm"}, "description": "Required for caution: the harm the evidence proves."},
			"evidence":  map[string]string{"type": "string", "description": "Required for caution: text copied exactly from review data that proves the harm."},
			"rationale": map[string]string{"type": "string", "description": "Optional brief reason without secrets or raw file contents."},
		},
		"required":             []string{"decision"},
		"additionalProperties": false,
	},
}

func parseReviewDecision(call model.Call) (allow bool, reason string, valid bool) {
	if call.Name != reviewDecisionTool.Name || call.ArgumentError != "" || !jsonwire.Valid([]byte(call.Arguments)) || !jsonwire.ValidWithinDepth(call.Arguments, 256) {
		return false, "", false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal([]byte(call.Arguments), &fields) != nil {
		return false, "", false
	}
	var decision string
	if json.Unmarshal(fields["decision"], &decision) != nil || (decision != "clear" && decision != "caution") {
		return false, "", false
	}
	if json.Unmarshal(fields["rationale"], &reason) != nil || reason == "" {
		reason = "No rationale provided."
	}
	if len(reason) > 240 {
		end := 240
		for !utf8.RuneStart(reason[end]) {
			end--
		}
		reason = reason[:end]
	}
	return decision == "clear", reason, true
}
