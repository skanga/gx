package session

import "strconv"

// fx pairs calls and receipts within a step. gx's operation ledger addresses
// them across the entire session. Assign a distinct key to each occurrence
// while retaining the original ID for editor, inspect, and provider replay.
func indexImportedCalls(state *snapshot) {
	reserved := map[string]bool{}
	repeated := false
	for _, op := range state.Operations {
		repeated = repeated || reserved[op.Call.ID]
		reserved[op.Call.ID] = true
	}
	if !repeated {
		return
	}
	operations := map[string][]int{}
	for i, op := range state.Operations {
		operations[op.Call.ID] = append(operations[op.Call.ID], i)
	}
	for _, m := range state.Messages {
		for _, c := range m.Calls {
			reserved[c.ID] = true
		}
	}
	current := map[string]string{}
	next := 1
	for i := range state.Messages {
		m := &state.Messages[i]
		for j := range m.Calls {
			c := &m.Calls[j]
			id := c.ID
			if current[id] != "" {
				for {
					key := "gx_call_" + strconv.Itoa(next)
					next++
					if reserved[key] {
						continue
					}
					reserved[key] = true
					c.ID, c.ImportedID = key, id
					if m.Chat != nil && len(m.Chat.CallIDs) == len(m.Calls) && m.Chat.CallIDs[j] == id {
						m.Chat.CallIDs[j] = key
					}
					break
				}
			}
			current[id] = c.ID
		}
		if m.Role == "tool" {
			id := m.ToolCallID
			if key := current[id]; key != "" {
				m.ToolCallID = key
				if queue := operations[id]; len(queue) > 0 {
					op := &state.Operations[queue[0]]
					if key != id {
						op.Call.ID, op.Call.ImportedID = key, id
					}
					operations[id] = queue[1:]
				}
			}
		}
		if key := current[m.ApprovalFeedbackFor]; key != "" {
			m.ApprovalFeedbackFor = key
		}
	}
	// The seals were built as source turns arrived. Their digests include
	// both the messages and the operation resolved by each receipt's key.
	ops := state.operationIndex()
	start := 0
	for i := range state.TurnSeals {
		seal := &state.TurnSeals[i]
		seal.Digest = state.turnDigest(start, *seal, ops)
		start = seal.End
	}
}
