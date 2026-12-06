package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"time"
)

// Confirmation returns yes, no, decline or cancel for a required boolean field.
type Confirmation func(ctx context.Context, server, message, field string) (string, error)

var ErrInputCancelled = errors.New("MCP question cancelled")

type inputRoundError string

func (e inputRoundError) Error() string { return string(e) }

const (
	malformedRound   inputRoundError = "the server's answer was malformed"
	unsupportedInput inputRoundError = "the server asked for input gx can't give"
	tooManyRounds    inputRoundError = "the server asked for input too many times"
)

// A state-only round asks the client to poll for completion. Keep the
// original arguments and the latest opaque state on the same connection.
func (c *rpcClient) callTool(ctx context.Context, m Match, args json.RawMessage, confirm Confirmation) (map[string]json.RawMessage, error) {
	params := map[string]any{"name": m.wireName, "arguments": args}
	cancelled := false
	for round := 1; ; round++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		result, err := c.call("tools/call", params)
		if cancelled {
			return nil, ErrInputCancelled
		}
		var kind string
		if err != nil || !c.modern || json.Unmarshal(result["resultType"], &kind) != nil || kind != "input_required" {
			return result, err
		}
		requests, err := inputRequests(result)
		if err != nil {
			return nil, err
		}
		if round >= 10 {
			return nil, tooManyRounds
		}
		delete(params, "requestState")
		delete(params, "inputResponses")
		if state := result["requestState"]; state != nil {
			params["requestState"] = state
		}
		if len(requests) != 0 {
			if confirm == nil {
				return nil, unsupportedInput
			}
			responses, interrupted, err := answerConfirmations(ctx, m.Server, requests, confirm)
			cancelled = interrupted
			if err != nil {
				return nil, err
			}
			params["inputResponses"] = responses
			continue
		}
		delay := time.Duration(min(250, 50<<min(round-1, 3))) * time.Millisecond
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
	}
}

func inputRequests(result map[string]json.RawMessage) ([]entry, error) {
	state := result["requestState"]
	if state != nil && state[0] != '"' {
		return nil, malformedRound
	}
	var requests []entry
	if raw := result["inputRequests"]; raw != nil {
		var err error
		requests, err = members(raw)
		if err != nil || len(requests) > 16 {
			return nil, malformedRound
		}

		for _, item := range requests {
			request, err := object(item.raw)
			if err != nil {
				return nil, malformedRound
			}
			switch string(request["method"]) {
			case `"elicitation/create"`, `"sampling/createMessage"`, `"roots/list"`:
			default:
				return nil, malformedRound
			}
		}
	}
	if len(requests) == 0 && state == nil {
		return nil, malformedRound
	}
	return requests, nil
}

type confirmationPrompt struct{ message, field string }

// Match credential names in snake_case, camelCase, acronyms and plain text.
var (
	camelBoundary   = regexp.MustCompile(`([a-z0-9])([A-Z])`)
	acronymBoundary = regexp.MustCompile(`([A-Z])([A-Z][a-z])`)
	fieldWords      = regexp.MustCompile(`[a-zA-Z0-9]+`)
)

func secretFieldText(s string) bool {
	s = camelBoundary.ReplaceAllString(s, "$1 $2")
	s = acronymBoundary.ReplaceAllString(s, "$1 $2")
	var previous string
	for _, word := range fieldWords.FindAllString(s, -1) {
		word = strings.ToLower(word)
		if secretTerms[word] || secretTerms[previous+word] {
			return true
		}
		previous = word
	}
	return false
}

var secretTerms = func() map[string]bool {
	terms := map[string]bool{}
	for _, term := range strings.Fields("token secret credential credentials password passcode passphrase otp pin apikey apitoken accesstoken refreshtoken authtoken bearertoken privatekey secretkey signingkey sshkey clientsecret authorizationcode recoverycode backupcode seedphrase recoveryphrase creditcard cardnumber securitycode paymentcredential paymentcredentials bankaccount socialsecurity cvv cvc paymentcard paymenttoken") {
		terms[term] = true
	}
	return terms
}()

func parseConfirmation(raw json.RawMessage) (confirmationPrompt, error) {
	var p confirmationPrompt
	request, err := object(raw)
	if err != nil {
		return p, malformedRound
	}
	if string(request["method"]) != `"elicitation/create"` {
		return p, unsupportedInput
	}
	params, err := object(request["params"])
	if err != nil || !jsonString(params["message"], &p.message) {
		return p, malformedRound
	}
	if mode := params["mode"]; mode != nil && string(mode) != `"form"` {
		return p, unsupportedInput
	}
	schema, err := object(params["requestedSchema"])
	if err != nil || string(schema["type"]) != `"object"` {
		return p, malformedRound
	}
	fields, err := members(schema["properties"])
	if err != nil {
		return p, malformedRound
	}
	if len(fields) != 1 {
		return p, unsupportedInput
	}
	field, err := object(fields[0].raw)
	if err != nil {
		return p, malformedRound
	}
	p.field = fields[0].name
	var required []string
	if string(field["type"]) != `"boolean"` || json.Unmarshal(schema["required"], &required) != nil || len(required) != 1 || required[0] != p.field {
		return p, unsupportedInput
	}
	var title, description string
	if field["title"] != nil && !jsonString(field["title"], &title) || field["description"] != nil && !jsonString(field["description"], &description) {
		return p, malformedRound
	}
	if secretFieldText(p.field) || secretFieldText(title) {
		return p, unsupportedInput
	}
	for _, detail := range []string{title, description} {
		if detail != "" {
			p.message += " " + detail
		}
	}
	return p, nil
}

func jsonString(raw json.RawMessage, dst *string) bool {
	return len(raw) > 0 && raw[0] == '"' && json.Unmarshal(raw, dst) == nil
}

func answerConfirmations(ctx context.Context, server string, requests []entry, confirm Confirmation) (json.RawMessage, bool, error) {
	prompts := make([]confirmationPrompt, len(requests))
	for i, item := range requests {
		p, err := parseConfirmation(item.raw)
		if err != nil {
			return nil, false, err
		}
		prompts[i] = p
	}

	cancelled := false
	var responses bytes.Buffer
	responses.WriteByte('{')
	for i, p := range prompts {
		answer := "cancel"
		var err error
		if !cancelled {
			answer, err = confirm(ctx, server, p.message, p.field)
		}
		cancelled = answer == "cancel"
		if err != nil {
			return nil, false, err
		}
		response := map[string]any{"action": answer}
		switch answer {
		case "yes", "no":
			response["action"] = "accept"
			response["content"] = map[string]bool{p.field: answer == "yes"}
		case "cancel", "decline":
		default:
			return nil, false, unsupportedInput
		}
		if i > 0 {
			responses.WriteByte(',')
		}
		responses.Write(requests[i].key)
		responses.WriteByte(':')
		raw, err := json.Marshal(response)
		if err != nil {
			return nil, false, err
		}
		responses.Write(raw)
	}
	responses.WriteByte('}')
	return responses.Bytes(), cancelled, nil
}
