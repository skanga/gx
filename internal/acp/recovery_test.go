package acp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"reflect"
	"testing"
	"time"

	"gx/internal/agent"
	"gx/internal/model"
	"gx/internal/session"
	"gx/internal/workspace"
)

type retryingEditorProvider struct{ requests int }

func (p *retryingEditorProvider) Turn(_ context.Context, _ []model.Message, _ []model.Tool, _ func(string)) (model.Message, error) {
	p.requests++
	if p.requests == 1 {
		return model.Message{}, &model.RetryFailure{Cause: "dropped", Label: "Connection lost", After: time.Millisecond, Err: errors.New("timeout")}
	}
	return model.Message{Role: "assistant", Content: "done"}, nil
}
func TestEditorRecoveryUpdates(t *testing.T) {
	ctx := context.Background()
	w, err := workspace.Open(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	stored := session.NewEphemeral(w.Root)
	defer stored.Close()
	v := &active{a: &agent.Agent{Provider: new(retryingEditorProvider), Session: stored, Workspace: w, Mode: "ask"}}
	var buffer bytes.Buffer
	s := server{out: json.NewEncoder(&buffer)}
	for _, prompt := range []string{"first", "second"} {
		if err := s.prompt(ctx, v, prompt, nil, nil, false); err != nil {
			t.Fatal(err)
		}
	}
	dec := json.NewDecoder(&buffer)
	var statuses []*model.RetryStatus
	for {
		var msg struct {
			Params struct {
				SessionID string
				Update    struct {
					SessionUpdate string
					Meta          struct{ FX map[string]json.RawMessage } `json:"_meta"`
				}
			}
		}
		if err := dec.Decode(&msg); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if msg.Params.Update.SessionUpdate != "session_info_update" {
			continue
		}
		raw := msg.Params.Update.Meta.FX["modelResponseRecovery"]
		var status *model.RetryStatus
		if msg.Params.SessionID != stored.ID() || json.Unmarshal(raw, &status) != nil {
			t.Fatal(msg)
		}
		statuses = append(statuses, status)
	}
	want := []*model.RetryStatus{
		{State: "waiting", Attempt: 1, Cause: "dropped", Message: "Connection lost · next try in 1s · attempt 1"},
		{State: "retrying", Attempt: 2, Cause: "dropped", Message: "Connection lost · retrying (try 2)"},
		{State: "recovered", Attempt: 2, Cause: "dropped"},
		nil,
	}
	if !reflect.DeepEqual(statuses, want) {
		raw, _ := json.Marshal(statuses)
		t.Fatalf("unexpected recovery updates: %s", raw)
	}
}
