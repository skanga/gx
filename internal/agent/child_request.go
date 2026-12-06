package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"

	"gx/internal/model"
	"gx/internal/profile"
	"gx/internal/session"
)

type childRequest struct {
	action, agent, message, instructions, report, model, effort, profile string
	agents                                                               []string
}

type childRequestProblem struct{ code, detail string }

var childActionFields = map[string][]string{
	"message": {"agent", "message", "instructions", "report", "model", "effort", "profile"},
	"wait":    {"agent"},
	"status":  {"agent"},
	"stop":    {"agent"},
	"approve": {"agent"},
	"close":   {"agent", "agents"},
	"deny":    {"agent", "message"},
}

const childNameRule = "agent must be a name of 1 to 64 characters: lowercase letters, digits, \"_\" or \"-\", starting with a letter or digit."
const childFieldsHelp = "message takes agent, message, instructions, report, model, effort, and profile; wait and status take an optional agent; stop and approve take agent; close takes agent or agents; deny takes agent and an optional message."
const childTargetRule = "stop, close, approve, and deny take the name of a subagent you started. Use parent only to send it a message."

func invalidChildJSON() *childRequestProblem {
	return &childRequestProblem{"invalid_json", "The arguments are not valid JSON. Send one JSON object with \"action\" and the fields that action takes."}
}

// encoding/json replaces invalid Unicode with U+FFFD. Verify the original text
// before decoding so a malformed message cannot be delivered with different content.
func validChildJSONText(data []byte) bool {
	if !utf8.Valid(data) {
		return false
	}
	for i := 0; i < len(data); i++ {
		if data[i] != '\\' {
			continue
		}
		i++
		if data[i] != 'u' {
			continue
		}
		v, _ := strconv.ParseUint(string(data[i+1:i+5]), 16, 16)
		i += 4
		if !utf16.IsSurrogate(rune(v)) {
			continue
		}
		if v > 0xdbff || len(data) < i+7 || string(data[i+1:i+3]) != `\u` {
			return false
		}
		next, err := strconv.ParseUint(string(data[i+3:i+7]), 16, 16)
		if err != nil || next < 0xdc00 || next > 0xdfff {
			return false
		}
		i += 6
	}
	return true
}

// The caller has validated JSON syntax. Retain field order for diagnostics and
// reject duplicate keys before selecting an action.
func childObject(raw []byte, typeError string) (map[string]json.RawMessage, []string, *childRequestProblem) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	start, _ := dec.Token()
	if start != json.Delim('{') {
		return nil, nil, &childRequestProblem{"invalid_field_type", typeError}
	}
	fields := map[string]json.RawMessage{}
	var order []string
	for dec.More() {
		key, _ := dec.Token()
		name := key.(string)
		if _, exists := fields[name]; exists {
			return nil, nil, invalidChildJSON()
		}
		var value json.RawMessage
		if err := dec.Decode(&value); err != nil {
			return nil, nil, invalidChildJSON()
		}
		fields[name] = value
		order = append(order, name)
	}
	return fields, order, nil
}

// Accept the original request wrapper as well as the flat schema advertised to models.
func decodeChildRequest(args string) (childRequest, *childRequestProblem) {
	var r childRequest
	data := []byte(args)
	if !json.Valid(data) || !validChildJSONText(data) {
		return r, invalidChildJSON()
	}
	fields, order, problem := childObject(data, "Subagent arguments must be a JSON object.")
	if problem != nil {
		return r, problem
	}
	if wrapped, present := fields["request"]; present {
		for _, name := range order {
			if name != "request" {
				return r, &childRequestProblem{"unknown_field", name + " cannot sit beside request. Put every field at the top level without request."}
			}
		}
		fields, order, problem = childObject(wrapped, "request must be an object. Put the fields at the top level instead.")
		if problem != nil {
			return r, problem
		}
	}
	action, present := fields["action"]
	if !present {
		return r, &childRequestProblem{"missing_field", "action is required: \"message\" with agent and message, \"wait\", \"status\", or \"stop\" or \"close\" or \"approve\" or \"deny\" with agent."}
	}
	if action[0] != '"' || json.Unmarshal(action, &r.action) != nil {
		return r, &childRequestProblem{"invalid_field_type", "action must be a string."}
	}
	allowed, known := childActionFields[r.action]
	if !known {
		return r, &childRequestProblem{"invalid_enum", "action must be \"message\", \"wait\", \"status\", \"stop\", \"close\", \"approve\", or \"deny\"."}
	}
	for _, name := range order {
		value := fields[name]
		if name == "action" || slices.Contains(allowed, name) {
			continue
		}
		if slices.Contains(childActionFields["message"], name) && (string(value) == `""` || string(value) == "false") {
			continue
		}
		return r, &childRequestProblem{"unknown_field", fmt.Sprintf("%s does not apply to %s. %s", name, r.action, childFieldsHelp)}
	}
	_, hasAgents := fields["agents"]
	if r.action == "close" && hasAgents {
		if _, hasAgent := fields["agent"]; hasAgent {
			return r, &childRequestProblem{"conflicting_fields", "close takes either agent or agents, not both."}
		}
		names, problem := decodeCloseNames(fields["agents"])
		r.agents = names
		return r, problem
	}
	for _, name := range allowed {
		value, present := fields[name]
		if !present {
			if name == "agent" && r.action != "wait" && r.action != "status" || name == "message" && r.action == "message" {
				detail := r.action + " needs " + name + "."
				switch r.action {
				case "message":
					detail = "message needs agent and message."
				case "close":
					detail = "close needs agent or agents."
				}
				return r, &childRequestProblem{"missing_field", detail}
			}
			continue
		}
		var text string
		if value[0] != '"' || json.Unmarshal(value, &text) != nil {
			return r, &childRequestProblem{"invalid_field_type", name + " must be a string."}
		}
		switch name {
		case "agent":
			r.agent = text
		case "message":
			r.message = text
		case "instructions":
			r.instructions = text
		case "report":
			r.report = text
		case "model":
			r.model = text
		case "effort":
			r.effort = text
		case "profile":
			r.profile = text
		}
	}
	problem = r.validate()
	return r, problem
}

func (r *childRequest) validate() *childRequestProblem {
	if r.action == "wait" || r.action == "status" && r.agent == "" {
		return nil
	}
	if r.agent != "parent" && !session.ValidChildName(r.agent) {
		return &childRequestProblem{"invalid_agent", childNameRule}
	}
	if r.agent == "parent" {
		if r.action != "message" && r.action != "status" {
			return &childRequestProblem{"invalid_agent", childTargetRule}
		}
		if r.instructions != "" || r.report != "" || r.model != "" || r.effort != "" || r.profile != "" {
			return &childRequestProblem{"invalid_parent_message", "A message to \"parent\" takes only message. Send it without instructions, report, model, effort or profile."}
		}
	}
	if len(r.instructions) > 64*1024 || strings.IndexByte(r.instructions, 0) >= 0 {
		return &childRequestProblem{"invalid_instructions", "instructions must be 1 to 65536 bytes of valid text with no NUL character. Leave the field out if you have none."}
	}
	if r.action == "message" && r.message == "" || len(r.message) > 64*1024 || strings.IndexByte(r.message, 0) >= 0 {
		return &childRequestProblem{"invalid_message", "message must be 1 to 65536 bytes of valid text with no NUL character. Send it again within that limit."}
	}
	if r.report != "" && r.report != "final" && r.report != "every_turn" && r.report != "never" {
		return &childRequestProblem{"invalid_report", "report must be \"final\", \"every_turn\", or \"never\". Leave the field out to keep the rule it has, which is final until you change it."}
	}
	if r.model != "" && !model.ValidModelID(r.model) {
		return &childRequestProblem{"invalid_model", "model must be 1 to 1024 bytes of valid text with no control character and no space at either end. Leave the field out to use the default."}
	}
	if r.effort != "" {
		var err error
		r.effort, err = model.ParseEffort(r.effort)
		if err != nil {
			return &childRequestProblem{"invalid_effort", "effort must be one word of up to 64 letters, digits, hyphens, underscores, or periods, such as low, medium or high. Leave the field out to use the default."}
		}
	}
	if r.profile != "" && !profile.ValidAgentProfileName(r.profile) {
		return &childRequestProblem{"invalid_profile", "profile must be 1 to 64 characters: lowercase letters, digits, \"-\" or \"_\". Leave the field out to start in the main profile."}
	}
	return nil
}

func decodeCloseNames(raw json.RawMessage) ([]string, *childRequestProblem) {
	var names []string
	var values []json.RawMessage
	if raw[0] != '[' || json.Unmarshal(raw, &values) != nil {
		return nil, &childRequestProblem{"invalid_field_type", "agents must be a list of strings."}
	}
	for _, value := range values {
		var name string
		if value[0] != '"' || json.Unmarshal(value, &name) != nil {
			return nil, &childRequestProblem{"invalid_field_type", "agents must be a list of strings."}
		}
		names = append(names, name)
	}
	if len(values) == 0 {
		return nil, &childRequestProblem{"invalid_agent", "close with agents needs at least one subagent name."}
	}
	if len(values) > session.MaxOpenChildren {
		return nil, &childRequestProblem{"invalid_agent", fmt.Sprintf("close takes at most %d subagent names at once. Split the list and try again.", session.MaxOpenChildren)}
	}
	unique := names[:0]
	for _, name := range names {
		if name == "parent" {
			return nil, &childRequestProblem{"invalid_agent", childTargetRule}
		}
		if !session.ValidChildName(name) {
			return nil, &childRequestProblem{"invalid_agent", childNameRule}
		}
		if !slices.Contains(unique, name) {
			unique = append(unique, name)
		}
	}
	return unique, nil
}
