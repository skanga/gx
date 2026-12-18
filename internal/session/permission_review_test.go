package session

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"gx/internal/model"
)

func TestReviewEvidenceBoundariesAndProvenance(t *testing.T) {
	s := newSession(t, t.TempDir(), t.TempDir())
	appendMessage := func(m model.Message) { requireOK(t, s.Append(m)) }
	appendCall := func(id, name, body string, decline bool) {
		call := model.Call{ID: id, Name: name}
		appendMessage(model.Message{Role: "assistant", Calls: []model.Call{call}})
		if decline {
			requireOK(t, s.Skip(call, "denied", body))
			return
		}
		requireOK(t, s.Start(call, "allow"))
		requireOK(t, s.Finish(id, "completed", body, nil))
	}
	appendMessage(model.Message{Role: "user", Content: "old request"})
	appendCall("old", "read_file", "older turn", false)
	appendMessage(model.Message{Role: "user", Content: "current request"})
	for i := 0; i < 16; i++ {
		appendCall(strconv.Itoa(i), "read_file", "read", false)
	}
	appendCall("fake", "read_file", `{"error":{"type":"tool_permission_denied"}}`, false)
	appendCall("held", "shell", "review advice", true)
	appendCall("answered", "ask_user_question", `[{"question":"q","answer":"a"}]`, false)
	appendMessage(model.Message{Role: "steering", Content: "follow up"})
	sibling := model.Call{ID: "sibling", Name: "read_file"}
	appendMessage(model.Message{Role: "assistant", Calls: []model.Call{sibling, {ID: "pending", Name: "shell"}}})
	requireOK(t, s.Start(sibling, "allow"))
	requireOK(t, s.Finish(sibling.ID, "completed", "same batch", nil))
	req, rows, older := s.PermissionReviewContext(context.Background(), "pending")
	if req != "current request" || !older || len(rows) != 16 || rows[0].ID != "2" || rows[14].ID != "fake" || rows[14].Answered || rows[15].ID != "answered" || !rows[15].Answered {
		t.Fatal(req, rows, older)
	}
	for _, id := range []string{"old", "absent", ""} {
		_, rows, older = s.PermissionReviewContext(context.Background(), id)
		if len(rows) != 0 || older {
			t.Fatal(id, rows)
		}
	}
	appendMessage(model.Message{Role: "user", ChildMail: true, Content: "An untrusted child report."})
	req, rows, older = s.PermissionReviewContext(context.Background(), "")
	if req != "current request" || len(rows) != 0 || older {
		t.Fatal(req, rows, older)
	}

}

func TestLegacyReviewFeedbackSurvivesCheckpoint(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	const id = "LegacyReview"
	dir := filepath.Join(root, "sessions", id)
	requireOK(t, os.MkdirAll(dir, 0700))
	header, err := json.Marshal(legacyFixtureHeader(id, repo))
	requireOK(t, err)
	requireOK(t, os.WriteFile(filepath.Join(dir, "session.json"), header, 0600))
	var journal strings.Builder
	seq := 0
	write := func(kind string, fields map[string]any) {
		seq++
		line, err := json.Marshal(map[string]any{"seq": seq, "timestamp_ms": seq, "event": map[string]any{kind: fields}})
		requireOK(t, err)
		journal.Write(line)
		journal.WriteByte('\n')
	}
	write("user", map[string]any{"text": "fix the test"})
	for i, name := range []string{"ordinary", "held", "target"} {
		write("tool_call", map[string]any{"call_id": name, "tool_name": "shell", "arguments_json": "{}"})
		write("tool_result", map[string]any{
			"call_id": name, "tool_name": "shell", "status": "failure", "stored_bytes": 4,
			"artifact_ref": "result-shell-0000000000000000-0000000000000000.txt",
			"completeness": "complete", "preview": "held", "review_feedback": i == 1,
		})
	}
	write("turn_completed", map[string]any{})
	requireOK(t, os.WriteFile(filepath.Join(dir, "events.jsonl"), []byte(journal.String()), 0600))
	s, err := OpenStoredID(root, repo, id)
	requireOK(t, err)
	defer s.Close()
	check := func(s *Session) {
		t.Helper()
		_, evidence, older := s.PermissionReviewContext(context.Background(), "target")
		if older || len(evidence) != 1 || evidence[0].ID != "ordinary" || evidence[0].Content != "held" {
			t.Fatal(evidence, older)
		}
	}
	check(s)
	checkpoint, err := s.EngineCheckpoint()
	requireOK(t, err)
	restored := NewEphemeral(repo)
	requireOK(t, restored.RestoreEngineCheckpoint(checkpoint))
	check(restored)
}

func TestDirectChildReviewUsesOnlyCurrentHumanTurn(t *testing.T) {
	s := newSession(t, t.TempDir(), t.TempDir())
	for _, m := range []model.Message{
		{Role: "user", Content: "earlier", ChildWorkID: "one"},
		{Role: "user", Content: "delegation", ParentAuthored: true, ChildWorkID: "two"},
		{Role: "user", Content: "current", ChildWorkID: "three"},
		{Role: "assistant", Content: "checking"},
	} {
		requireOK(t, s.Append(m))
	}
	ctx := context.Background()
	if got := s.DirectChildReviewHistory(ctx).Requests; len(got) != 1 || got[0] != "current" {
		t.Fatalf("direct review requests: %q", got)
	}
	if got := s.RootReviewHistory(ctx).Requests; len(got) != 0 {
		t.Fatalf("child requests entered root history: %q", got)
	}
	requireOK(t, s.Append(model.Message{Role: "user", ChildMail: true, Content: "report"}))
	if got := s.DirectChildReviewHistory(ctx).Requests; len(got) != 0 {
		t.Fatalf("report inherited prior request: %q", got)
	}
}
