package agent

import (
	"errors"
	"strconv"
	"strings"
	"unicode/utf8"

	"gx/internal/model"
)

// projectCallIDs gives the session ledger a unique ID for each requested
// operation. Some compatible APIs number their calls from zero in every reply.
// Project before storing the assistant message or executing any call so that
// both transports replay the same ID in the call and its result.
func projectCallIDs(reply model.Message, history []model.Message) (model.Message, error) {
	if len(reply.Calls) == 0 {
		return reply, nil
	}
	if reply.Role != "assistant" {
		return model.Message{}, errors.New("tool calls require an assistant reply")
	}
	used := make(map[string]bool)
	for _, msg := range history {
		for _, call := range msg.Calls {
			used[call.ID] = true
		}
		if msg.Role == "tool" {
			used[msg.ToolCallID] = true
		}
	}
	// Reserve every original ID before assigning aliases, including IDs of
	// later calls in this batch. A provider may itself emit gx_call_N IDs.
	batch := make(map[string]bool, len(reply.Calls))
	for _, call := range reply.Calls {
		if strings.Trim(call.ID, " \t\r\n") == "" {
			return model.Message{}, errors.New("tool call ID is missing")
		}
		if batch[call.ID] {
			return model.Message{}, errors.New("duplicate tool call ID in provider reply")
		}
		batch[call.ID] = true
	}
	reply = reply.Clone()
	next := 1
	for i, call := range reply.Calls {
		if !used[call.ID] && len(call.ID) <= 256 && utf8.ValidString(call.ID) {
			continue
		}
		for {
			candidate := "gx_call_" + strconv.Itoa(next)
			next++
			if !used[candidate] && !batch[candidate] {
				reply.Calls[i].ID = candidate
				if reply.Chat != nil && len(reply.Chat.CallIDs) == len(reply.Calls) && reply.Chat.CallIDs[i] == call.ID {
					reply.Chat.CallIDs[i] = candidate
				}
				break
			}
		}
	}
	return reply, nil
}
