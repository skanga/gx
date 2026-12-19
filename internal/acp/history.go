package acp

import (
	"encoding/json"
	"path/filepath"
	"time"

	"gx/internal/model"
	"gx/internal/session"
)

const maxEditorTimestamp int64 = 253402300799999 // Last millisecond of 9999 UTC.

func (s *server) list(params json.RawMessage) (any, *rpcError) {
	var filter map[string]json.RawMessage
	if params != nil && (json.Unmarshal(params, &filter) != nil || filter == nil) {
		return nil, &rpcError{-32602, "Invalid params"}
	}
	var cwd, afterID string
	var after int64
	if raw := filter["cwd"]; raw != nil && string(raw) != "null" {
		if json.Unmarshal(raw, &cwd) != nil || !filepath.IsAbs(cwd) {
			return nil, &rpcError{-32602, "Invalid params"}
		}
	}
	if raw := filter["cursor"]; raw != nil && string(raw) != "null" {
		var cursor string
		if json.Unmarshal(raw, &cursor) != nil {
			return nil, &rpcError{-32602, "Invalid params"}
		}
		var err error
		after, afterID, err = session.ParseEditorCursor(cursor)
		if err != nil {
			return nil, &rpcError{-32602, "Invalid params"}
		}
	}
	if s.opts.Storage == "" {
		return object{"sessions": []object{}}, nil
	}
	var page session.Page
	var err error
	if s.parked != nil {
		var active *session.Session
		if v := s.active; v != nil && !v.kernel {
			active = v.a.Session
		}
		page = session.MemoryEditorPage(s.parked, active, cwd, after, afterID)
	} else {
		page, err = s.listing.SavedWorkspacePage(s.opts.Storage, cwd, 100, after, afterID)
	}
	rows := []object{}
	if err != nil {
		return object{"sessions": rows}, nil
	}
	for _, entry := range page.Sessions {
		if !filepath.IsAbs(entry.Workspace) {
			continue
		}
		row := object{"sessionId": entry.ID, "cwd": entry.Workspace}
		if entry.Title != "" {
			row["title"] = entry.Title
		}
		if entry.Updated >= 0 && entry.Updated <= maxEditorTimestamp {
			row["updatedAt"] = time.UnixMilli(entry.Updated).UTC().Format(time.RFC3339)
		}
		rows = append(rows, row)
	}
	result := object{"sessions": rows}
	if page.More {
		result["nextCursor"] = page.Cursor
	}
	return result, nil
}

func (s *server) update(id string, data object) error {
	// Standalone notices are separate messages from the assistant reply.
	if data["sessionUpdate"] == "agent_message_chunk" && data["messageId"] == nil {
		data["messageId"] = newMessageID()
	}
	return s.send(object{"method": "session/update", "params": object{"sessionId": id, "update": data}})
}

func (s *server) sessionInfo(saved *session.Session) error {
	title, updated := saved.DisplayMetadata()
	update := object{"sessionUpdate": "session_info_update", "title": title, "updatedAt": time.UnixMilli(max(0, min(updated.UnixMilli(), maxEditorTimestamp))).UTC().Format(time.RFC3339)}
	if s.embeddedClient {
		id, pending, last := saved.ClientTurns()
		details := object{"resumable": pending, "turnId": id, "lastTurnId": last, "nextFollowUp": saved.NextFollowUp().ID}
		if calls := saved.AmbiguousCalls(); len(calls) > 0 {
			running := make([]object, 0, len(calls))
			for _, op := range calls {
				call := op.Call
				running = append(running, object{"id": call.ID, "name": call.Name, "arguments": call.Arguments})
			}
			details["runningCalls"] = running
		}
		update["_meta"] = object{"fx": details}
	}
	return s.update(saved.ID(), update)
}

func (s *server) replay(saved *session.Session) error {
	id := saved.ID()
	messages, operations, interruptions := saved.EditorTranscript()
	var earlier []session.Operation
	byID := map[string][]session.Operation{}
	ops := map[string]session.Operation{}
	for _, op := range operations {
		ops[op.Call.ID] = op
		byID[op.Call.ID] = append(byID[op.Call.ID], op)
	}
	results := map[string]model.Message{}
	for _, m := range messages {
		if m.Role == "tool" && !m.InterruptedTool {
			results[m.ToolCallID] = m
		}
	}
	tool := func(c model.Call) error {
		update := func(status, result string) error {
			card := toolUpdate(c, status, result)
			nameOutputSource(card, earlier, s.workspaceRoot)
			if name, started := card["name"].(string); started {
				if op := ops[c.ID]; op.Call.MCPTool != "" && op.Call.MCPServer != "" {
					setMCPCardIdentity(card, op.Call.MCPServer, op.Call.MCPTool, op.Call.MCPTitle)
				} else if identity, ok := saved.MCPToolIdentity(name); ok {
					setMCPCardIdentity(card, identity.Server, identity.Tool, identity.Title)
				}
			}
			return s.update(id, card)
		}
		if err := update("started", ""); err != nil {
			return err
		}
		m, ok := results[c.ID]
		if !ok {
			return nil
		}
		delete(results, c.ID)
		status, result := "completed", m.Content
		if m.ToolFailed {
			status = "error"
		}
		if op, ok := ops[c.ID]; ok {
			status = op.Status
			if op.DisplayError != "" {
				result = op.DisplayError
			}
		}
		return update(status, result)
	}
	for i, m := range messages {
		var messageID, messageKind string
		chunk := func(kind string, content object) error {
			if messageKind != kind {
				messageKind, messageID = kind, newMessageID()
			}
			update := object{"sessionUpdate": kind, "messageId": messageID, "content": content}
			if kind == "user_message_chunk" && m.Role == "steering" && !m.ChildMail {
				update["_meta"] = steeringMetadata(nil, m.ClientTurnID)
			}
			return s.update(id, update)
		}
		text := func(kind, value string) error {
			if value == "" {
				return nil
			}
			return chunk(kind, object{"type": "text", "text": value})
		}
		switch m.Role {
		case "user", "steering":
			if err := text("user_message_chunk", m.Content); err != nil {
				return err
			}
			for _, img := range m.Images {
				block := object{"type": "image", "mimeType": img.MediaType}
				if img.Base64 != "" {
					block["data"] = img.Base64
				} else if img.SourceRef == "" || img.DroppedDigest != "" {
					continue
				}
				if img.SourceRef != "" {
					block["sourceRef"] = img.SourceRef
				}
				if err := chunk("user_message_chunk", block); err != nil {
					return err
				}
			}
		case "assistant":
			if err := text("agent_message_chunk", m.Content); err != nil {
				return err
			}
			// An interrupted call and its synthetic receipt belong to model
			// recovery. The editor shows the partial reply and cancellation.
			if m.InterruptedTool {
				break
			}
			for _, c := range m.Calls {
				if err := tool(c); err != nil {
					return err
				}
			}
		case "tool":
			if queue := byID[m.ToolCallID]; len(queue) > 0 {
				earlier = append(earlier, queue[0])
				byID[m.ToolCallID] = queue[1:]
			}
			if _, unmatched := results[m.ToolCallID]; unmatched && !m.InterruptedTool {
				c := ops[m.ToolCallID].Call
				if c.ID == "" {
					c = model.Call{ID: m.ToolCallID, Name: "tool"}
				}
				if err := tool(c); err != nil {
					return err
				}
			}
		}
		if err := text("agent_message_chunk", m.InterruptedReply); err != nil {
			return err
		}
		if notice := interruptions[i]; notice != "" {
			if err := s.update(id, object{"sessionUpdate": "agent_message_chunk", "content": object{"type": "text", "text": notice}}); err != nil {
				return err
			}
		}
	}
	return nil
}
