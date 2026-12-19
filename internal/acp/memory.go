package acp

import (
	"context"
	"encoding/json"
	"os"

	"gx/internal/agent"
	"gx/internal/session"
)

func (s *server) openEditor(ctx context.Context, cwd, id string, kernel bool, kernelID string) (*agent.Agent, error) {
	if !kernel && s.parked == nil {
		return s.opts.Open(ctx, cwd, id)
	}
	var previous *session.MemoryEditorRecord
	var run *agent.Agent
	var err error
	if kernel {
		id = kernelID
		run, err = s.opts.NewKernel(ctx)
	} else {
		if id != "" {
			record, ok := s.parked[id]
			if !ok {
				return nil, os.ErrNotExist
			}
			previous = &record
		}
		run, err = s.opts.Open(ctx, cwd, "")
	}
	if err != nil {
		return nil, err
	}
	if err = run.Session.StartMemoryEditor(id, previous); err != nil {
		run.Session.Close()
		return nil, err
	}
	return run, nil
}

func (s *server) removeMemory(raw json.RawMessage) (any, *rpcError) {
	if raw == nil {
		return nil, &rpcError{-32602, "Missing params"}
	}
	var fields map[string]json.RawMessage
	var id string
	if json.Unmarshal(raw, &fields) != nil || json.Unmarshal(fields["sessionId"], &id) != nil || id == "" {
		return nil, &rpcError{-32602, "Missing sessionId"}
	}
	if v := s.active; v != nil && !v.kernel && v.a.Session.ID() == id {
		if err := s.releaseSession(); err != nil {
			return nil, &rpcError{-32603, "Failed to remove session"}
		}
	}
	delete(s.parked, id)
	return json.RawMessage("null"), nil
}
