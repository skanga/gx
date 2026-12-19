package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"

	"gx/internal/agent"
	"gx/internal/mcp"
	"gx/internal/model"
	"gx/internal/session"
)

var hostToolName = regexp.MustCompile("^[A-Za-z0-9_-]{1,64}$")

func (s *server) configureHostTools(run *agent.Agent, raw json.RawMessage) error {
	if !s.embeddedClient || raw == nil {
		return nil
	}
	host, err := s.hostTools(raw, run)
	if err == nil {
		run.HostTools = host
	}
	return err
}

func (s *server) hostTools(raw json.RawMessage, run *agent.Agent) (*agent.HostTools, error) {
	var entries []struct {
		Name             string
		Description      *string
		InputSchema      json.RawMessage
		ProviderExecuted bool
		Writes           *bool
		Idempotent       bool
	}
	if json.Unmarshal(raw, &entries) != nil || entries == nil {
		return nil, errors.New("expected host tool descriptors")
	}
	schemas := map[string]json.RawMessage{}
	registry := &agent.HostTools{Concurrent: make(map[string]bool)}
	for _, entry := range entries {
		if _, exists := schemas[entry.Name]; exists || !hostToolName.MatchString(entry.Name) {
			return nil, errors.New("invalid or duplicate host tool name")
		}
		schemas[entry.Name] = entry.InputSchema
		if entry.ProviderExecuted {
			schemas[entry.Name] = nil
			if entry.Name != "web_search" {
				return nil, fmt.Errorf("unsupported provider tool %q", entry.Name)
			}
			if run == nil {
				continue
			}
			if client, ok := run.Provider.(interface{ GatewaySearchTool() (model.Tool, error) }); ok {
				tool, err := client.GatewaySearchTool()
				if err != nil {
					return nil, err
				}
				if tool.GatewayID != "" {
					registry.Tools = append(registry.Tools, tool)
				}
			}
			continue
		}
		var schema map[string]any
		decoder := json.NewDecoder(bytes.NewReader(entry.InputSchema))
		decoder.UseNumber()
		if entry.Description == nil || len(*entry.Description) > 65536 || len(entry.InputSchema) > 65536 || decoder.Decode(&schema) != nil || schema == nil {
			return nil, fmt.Errorf("invalid host tool descriptor %q", entry.Name)
		}
		concurrent := entry.Idempotent
		if entry.Writes != nil {
			concurrent = !*entry.Writes
		}
		registry.Concurrent[entry.Name] = concurrent
		registry.Tools = append(registry.Tools, model.Tool{Name: entry.Name, Description: *entry.Description, Parameters: schema})
	}
	// Initialization validates the descriptors before there is an active session.
	if run == nil {
		return registry, nil
	}
	sessionID := run.Session.ID()
	registry.Execute = func(ctx context.Context, call model.Call) (session.ToolResultRecord, bool, error) {
		var record session.ToolResultRecord
		schema := schemas[call.Name]
		if schema == nil {
			return record, true, fmt.Errorf("unknown host tool: %s", call.Name)
		}
		input := json.RawMessage(mcp.RepairArguments(schema, call.Arguments))
		if !json.Valid(input) {
			return record, true, errors.New("invalid host tool input")
		}
		seq := s.sequence.Add(1)
		key := fmt.Sprint(seq)
		ch := make(chan packet, 1)
		s.pending.Store(key, outboundReply{ch: ch, hostContext: ctx})
		defer s.pending.Delete(key)
		err := s.send(object{"method": "libfx/tool_call", "id": seq, "params": object{"sessionId": sessionID, "name": call.Name, "input": input, "toolCallId": call.ID}})
		if err != nil {
			return record, true, err
		}
		reply, ok := s.awaitHostReply(ctx, key, seq, ch)
		if !ok {
			return record, true, ctx.Err()
		}
		var result struct {
			Content     *string
			ContentType string
			IsError     bool
		}
		if reply.Error != nil || json.Unmarshal(reply.Result, &result) != nil || result.Content == nil {
			return record, true, errors.New("invalid host tool result")
		}
		record.Text = *result.Content
		if result.ContentType != "rich" {
			return record, result.IsError, nil
		}
		var rich struct {
			Text   *string
			Images []promptBlock
		}
		if json.Unmarshal([]byte(record.Text), &rich) != nil || rich.Text == nil || rich.Images == nil || len(rich.Images) > 8 {
			return session.ToolResultRecord{}, true, errors.New("invalid rich tool result")
		}
		record.Text = *rich.Text
		for _, block := range rich.Images {
			if block.Type != "image" {
				return session.ToolResultRecord{}, true, errors.New("invalid host tool image")
			}
			img, issue := block.image(true, nil)
			if issue != nil {
				return session.ToolResultRecord{}, true, errors.New(issue.Message)
			}
			record.Images = append(record.Images, img)
		}
		return record, result.IsError, nil
	}
	return registry, nil
}

func (s *server) awaitHostReply(ctx context.Context, key string, seq uint64, ch <-chan packet) (packet, bool) {
	select {
	case reply, ok := <-ch:
		return reply, ok
	case <-ctx.Done():
		if s.withdrawOutbound(key, seq) {
			return packet{}, false
		}
		// The reader claimed the request first and owns the reply channel.
		reply, ok := <-ch
		return reply, ok
	}
}

// A worker only proceeds after the SDK acknowledges its store's append.
func (s *server) appendJournal(ctx context.Context, id, kind string, data any) error {
	seq := s.sequence.Add(1)
	key := fmt.Sprint(seq)
	ch := make(chan packet, 1)
	s.pending.Store(key, outboundReply{ch: ch, hostContext: ctx})
	defer s.pending.Delete(key)
	if err := s.send(object{"method": "libgx/journal_append", "id": seq, "params": object{"sessionId": id, "type": kind, "data": data}}); err != nil {
		return err
	}
	reply, ok := s.awaitHostReply(ctx, key, seq, ch)
	if !ok {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errors.New("journal host disconnected")
	}
	if reply.Error != nil || string(reply.Result) != "true" {
		return errors.New("journal append was not acknowledged")
	}
	return nil
}
