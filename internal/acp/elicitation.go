package acp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"gx/internal/jsonwire"
	"gx/internal/mcp"
)

func (s *server) editorElicitation(sessionID string) mcp.Confirmation {
	return func(ctx context.Context, serverName string, form mcp.Form) (answer mcp.FormAnswer, err error) {
		if err := ctx.Err(); err != nil {
			return answer, err
		}
		seq := s.sequence.Add(1)
		key := fmt.Sprint(seq)
		ch := make(chan packet, 1)
		s.pending.Store(key, ch)
		defer s.pending.Delete(key)
		params := object{"sessionId": sessionID}
		urlID := ""
		if link := form.Browser; link != nil {
			urlID = "gx-" + key
			params["mode"], params["url"], params["elicitationId"] = "url", link.URL, urlID
			params["message"] = fmt.Sprintf("gx received a URL request from MCP server %s for host %s. %s", serverName, link.Host, form.Message)
		} else {
			schema, err := form.EditorSchema()
			if err != nil {
				return answer, err
			}
			params["mode"], params["requestedSchema"] = "form", schema
			params["message"] = fmt.Sprintf("gx received a form request from MCP server %s. %s", serverName, form.Message)
		}
		if form.Metadata != nil {
			if form.Metadata[0] != '{' {
				return answer, errors.New("invalid editor form metadata")
			}
			params["_meta"] = form.Metadata
		}
		if id := mcp.ToolCallID(ctx); id != "" {
			params["toolCallId"] = id
		}
		if observer, ok := mcp.ObserverFrom(ctx).(*observedMCPStep); ok {
			id := observer.beginInput(mcp.ToolCallID(ctx), serverName, params["message"].(string), form, seq)
			defer func() {
				waitErr := err
				if errors.Is(context.Cause(ctx), mcp.ErrOperationTimeout) {
					waitErr = mcp.ErrOperationTimeout
				}
				observer.endInput(id, form, answer, waitErr)
			}()
		}
		if err := s.send(object{"id": seq, "method": "elicitation/create", "params": params}); err != nil {
			return answer, err
		}
		select {
		case <-ctx.Done():
			if _, pending := s.pending.LoadAndDelete(key); pending {
				_ = s.send(object{"method": "$/cancel_request", "params": object{"requestId": seq}})
			}
			return answer, ctx.Err()
		case reply := <-ch:
			if reply.Error != nil {
				return answer, errors.New("invalid editor elicitation response")
			}
			answer, err = parseEditorAnswer(reply.Result, urlID != "")
			if err == nil && answer.Action == "accept" && urlID != "" {
				answer.OnComplete = func() { _ = s.send(object{"method": "elicitation/complete", "params": object{"elicitationId": urlID}}) }
			}
			return answer, err
		}
	}
}

// Only an accepted form carries content back to the server that asked.
func parseEditorAnswer(raw json.RawMessage, url bool) (mcp.FormAnswer, error) {
	var fields map[string]json.RawMessage
	var answer mcp.FormAnswer
	invalid := errors.New("invalid editor elicitation response")
	if len(raw) > 128<<10 || jsonwire.ExceedsDepth(raw, 128) {
		return answer, invalid
	}
	if json.Unmarshal(raw, &fields) != nil || json.Unmarshal(fields["action"], &answer.Action) != nil {
		return answer, invalid
	}
	switch answer.Action {
	case "cancel", "decline":
		return answer, nil
	case "accept":
		if url {
			if fields["content"] != nil {
				return mcp.FormAnswer{}, invalid
			}
			return answer, nil
		}
		if json.Unmarshal(fields["content"], &answer.Content) == nil && answer.Content != nil {
			return answer, nil
		}
	}
	return mcp.FormAnswer{}, invalid
}
