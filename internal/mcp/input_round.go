package mcp

import (
	"context"
	"encoding/json"
	"time"
)

type inputRoundError string

func (e inputRoundError) Error() string { return string(e) }

const (
	malformedRound   inputRoundError = "the server's answer was malformed"
	unsupportedInput inputRoundError = "the server asked for input gx can't give"
	tooManyRounds    inputRoundError = "the server asked for input too many times"
)

// A state-only round asks the client to poll for completion. Keep the
// original arguments and the latest opaque state on the same connection.
func (c *rpcClient) callTool(ctx context.Context, m Match, args json.RawMessage) (map[string]json.RawMessage, error) {
	params := map[string]any{"name": m.wireName, "arguments": args}
	for round := 1; ; round++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		result, err := c.call("tools/call", params)
		var kind string
		if err != nil || !c.modern || json.Unmarshal(result["resultType"], &kind) != nil || kind != "input_required" {
			return result, err
		}
		count, err := inputRequestCount(result)
		if err != nil {
			return nil, err
		}
		if round >= 10 {
			return nil, tooManyRounds
		}
		if count != 0 {
			// gx currently advertises no input capabilities.
			return nil, unsupportedInput
		}
		params["requestState"] = result["requestState"]
		delay := time.Duration(min(250, 50<<min(round-1, 3))) * time.Millisecond
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(delay):
		}
	}
}

func inputRequestCount(result map[string]json.RawMessage) (int, error) {
	state := result["requestState"]
	if state != nil && state[0] != '"' {
		return 0, malformedRound
	}
	var count int
	if raw := result["inputRequests"]; raw != nil {
		requests, err := members(raw)
		if err != nil || len(requests) > 16 {
			return 0, malformedRound
		}
		count = len(requests)
		for _, item := range requests {
			request, err := object(item.raw)
			if err != nil {
				return 0, malformedRound
			}
			switch string(request["method"]) {
			case `"elicitation/create"`, `"sampling/createMessage"`, `"roots/list"`:
			default:
				return 0, malformedRound
			}
		}
	}
	if count == 0 && state == nil {
		return 0, malformedRound
	}
	return count, nil
}
