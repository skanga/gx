package agent

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/session"
)

func TestStoredCallIDsKeepUsableProviderIdentities(t *testing.T) {
	history := []model.Message{{Role: "assistant", Calls: []model.Call{{ID: "call_0"}}}, {Role: "tool", ToolCallID: "gx_call_2"}}
	reply := model.Message{Role: "assistant", Calls: []model.Call{{ID: "call_0"}, {ID: "gx_call_1"}, {ID: strings.Repeat("a", 65)}, {ID: "tool.read:7"}}}
	for range 2 {
		message, err := projectCallIDs(reply, history)
		if err != nil {
			t.Fatal(err)
		}
		var ids []string
		for _, c := range message.Calls {
			ids = append(ids, c.ID)
		}
		if !reflect.DeepEqual(ids, []string{"gx_call_3", "gx_call_1", strings.Repeat("a", 65), "tool.read:7"}) {
			t.Fatal(ids)
		}
	}
	if reply.Calls[0].ID != "call_0" {
		t.Fatal("modified source reply")
	}
	for _, ids := range [][]string{{""}, {" "}, {"same", "same"}} {
		bad := model.Message{Role: "assistant"}
		for _, id := range ids {
			bad.Calls = append(bad.Calls, model.Call{ID: id})
		}
		if got, err := projectCallIDs(bad, history); err == nil || len(got.Calls) > 0 {
			t.Fatal("accepted malformed reply", ids)
		}
	}
}

func TestReusedCallIDCompletesAndResumes(t *testing.T) {
	a, store := newTestAgent(t, "auto")
	original := toolCall("call_0", "list_files", map[string]string{})
	a.Provider = scripted(t, []model.Call{original, original}, nil)
	if err := a.Run(context.Background(), "inspect twice"); err != nil {
		t.Fatal(err)
	}
	id := a.Session.ID()
	if err := a.Session.Close(); err != nil {
		t.Fatal(err)
	}
	reopened, err := session.OpenID(store, a.Workspace.Root, id)
	if err != nil {
		t.Fatal(err)
	}
	a.Session = reopened
	messages := a.Session.Messages()
	if len(messages) != 6 {
		t.Fatalf("got %d messages", len(messages))
	}
	for _, i := range []int{1, 3} {
		if messages[i].Calls[0].ID != messages[i+1].ToolCallID {
			t.Fatal("mismatched persisted result")
		}
	}
	if messages[1].Calls[0].ID == messages[3].Calls[0].ID {
		t.Fatal("operations share ledger ID")
	}
}
