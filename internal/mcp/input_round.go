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

type declinedInputKey struct{}

func reportDeclinedInput(ctx context.Context, reason string) {
	if report, _ := ctx.Value(declinedInputKey{}).(func(string)); report != nil {
		report(reason)
	}
}

type callIDKey struct{}

func WithToolCallID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, callIDKey{}, id)
}
func ToolCallID(ctx context.Context) string { id, _ := ctx.Value(callIDKey{}).(string); return id }

// EditorInputMode limits elicitation to modes negotiated with an ACP client.
type EditorInputMode uint8

const (
	EditorForm EditorInputMode = 1 << iota
	EditorURL
)

// Zero keeps the terminal's existing form and URL support.
func (m EditorInputMode) allows(mode EditorInputMode) bool { return m == 0 || m&mode != 0 }
func (m EditorInputMode) capabilities() map[string]any {
	modes := map[string]any{}
	if m.allows(EditorForm) {
		modes["form"] = struct{}{}
	}
	if m.allows(EditorURL) {
		modes["url"] = struct{}{}
	}
	return modes
}

type Confirmation func(ctx context.Context, server string, form Form) (FormAnswer, error)

var ErrInputCancelled = errors.New("MCP question cancelled")

type inputRoundError string

func (e inputRoundError) Error() string { return string(e) }

const (
	unshowableForm    inputRoundError = "gx can't show the form: it is invalid, has a field type gx doesn't support, or asks for a secret"
	unsafeDestination inputRoundError = "the link in it is not a safe web address"
	malformedRound    inputRoundError = "the server's answer was malformed"
	unsupportedInput  inputRoundError = "the server asked for input gx can't give"
	tooManyRounds     inputRoundError = "the server asked for input too many times"
)

// A state-only round asks the client to poll for completion. Keep the
// original arguments and the latest opaque state on the same connection.
func (c *rpcClient) callTool(ctx context.Context, m Match, args json.RawMessage, confirm Confirmation) (map[string]json.RawMessage, error) {
	params := map[string]any{"name": m.wireName, "arguments": args}
	if !c.modern && confirm != nil {
		return c.legacyTool(ctx, m.Server, params, confirm)
	}
	cancelled := false
	for round := 1; ; round++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		result, err := c.toolRound(ctx, params, m.projections)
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
			responses, interrupted, err := answerConfirmations(ctx, m.Server, requests, c.editorInput, confirm)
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

func (c *rpcClient) independentCalls() bool {
	return c.modern && (c.http != nil || (!c.sharedPeer || c.ownerRequestCancellation) && c.writeDeadline != nil)
}

func (c *rpcClient) toolRound(ctx context.Context, params map[string]any, fields []projection) (map[string]json.RawMessage, error) {
	req := c.request("tools/call", params)
	defer c.watchTool(ctx, req)()
	if c.independentCalls() {
		var msg map[string]json.RawMessage
		var err error
		if c.http != nil {
			msg, err = c.http.exchangeContext(ctx, req, true, fields)
		} else {
			msg, err = c.exchangeStdio(req, "tools/call", ctx)
		}
		if err != nil {
			return nil, err
		}
		return rpcResult(msg)
	}
	return c.callRequest(req, "tools/call")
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

func jsonString(raw json.RawMessage, dst *string) bool {
	return len(raw) > 0 && raw[0] == '"' && json.Unmarshal(raw, dst) == nil
}

func answerConfirmations(ctx context.Context, server string, requests []entry, modes EditorInputMode, confirm Confirmation) (json.RawMessage, bool, error) {
	prompts := make([]Form, len(requests))
	for i, item := range requests {
		p, err := parseConfirmation(item.raw)
		if err != nil {
			return nil, false, err
		}
		if p.Browser != nil && !modes.allows(EditorURL) || p.Browser == nil && !modes.allows(EditorForm) {
			return nil, false, unsupportedInput
		}
		prompts[i] = p
	}

	cancelled := false
	var responses bytes.Buffer
	responses.WriteByte('{')
	for i, p := range prompts {
		answer := FormAnswer{Action: "cancel"}
		var err error
		if !cancelled {
			answer, err = confirm(ctx, server, p)
		}
		cancelled = answer.Action == "cancel"
		if err != nil {
			return nil, false, err
		}
		raw, err := p.CanonicalResponse(answer)
		if err != nil {
			return nil, false, err
		}
		if i > 0 {
			responses.WriteByte(',')
		}
		responses.Write(requests[i].key)
		responses.WriteByte(':')
		if len(raw) > 128<<10 {
			return nil, false, malformedRound
		}
		responses.Write(raw)
	}
	responses.WriteByte('}')
	return responses.Bytes(), cancelled, nil
}

func inputResponse(p Form, answer FormAnswer) (map[string]any, error) {
	response := map[string]any{"action": answer.Action}
	switch answer.Action {
	case "accept":
		if p.Browser != nil {
			if answer.Content != nil {
				return nil, malformedRound
			}
			break
		}
		if !p.valid(answer.Content) {
			return nil, malformedRound
		}
		response["content"] = answer.Content
	case "cancel", "decline":
	default:
		return nil, unsupportedInput
	}
	return response, nil
}

// CanonicalResponse validates an editor answer and encodes the fields sent to the MCP server.
func (p Form) CanonicalResponse(answer FormAnswer) ([]byte, error) {
	response, err := inputResponse(p, answer)
	if err != nil {
		return nil, err
	}
	return json.Marshal(response)
}
