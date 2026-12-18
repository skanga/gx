package session

import (
	"context"
	"strings"
	"testing"

	"gx/internal/model"
)

func TestChildPurpose(t *testing.T) {
	for _, tc := range []struct{ task, want string }{
		{" \n\tReview src/stats.go.  \r\nThen report.", "Review src/stats.go."},
		{"Build\tthe fix", "Build"},
		{"\t \n", ""},
		{strings.Repeat("é", 60), strings.Repeat("é", 48) + "…"},
		{strings.Repeat("x", 100), strings.Repeat("x", 100)},
	} {
		if got := childPurpose(tc.task); got != tc.want {
			t.Errorf("childPurpose(%q) = %q; want %q", tc.task, got, tc.want)
		}
	}
}

func TestChildWorkFromOlderTranscript(t *testing.T) {
	profile, repo := t.TempDir(), t.TempDir()
	parent, err := Open(profile, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	child, err := parent.OpenChild("reviewer")
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []model.Message{{Role: "user", Content: "First task\nMore detail"}, {Role: "assistant", Content: "Done."}} {
		if err := child.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	if err := child.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := parent.SavedChildWork("reviewer")
	if err != nil || got != (ChildWork{Purpose: "First task", Outcome: "completed"}) {
		t.Fatal(got, err)
	}
}

func TestUnansweredChildRecoverySurvivesAnotherReopen(t *testing.T) {
	parent, err := Open(t.TempDir(), t.TempDir(), false)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	child, err := parent.OpenChild("reviewer")
	if err != nil {
		t.Fatal(err)
	}
	if err := child.BeginTurn(model.Message{Role: "user", ChildWorkID: "accepted", Content: "Start the first job."}, "system", false); err != nil {
		t.Fatal(err)
	}
	if removed, err := child.DiscardUnansweredChildTurn("unstarted"); removed || err != nil {
		t.Fatal(removed, err)
	}
	if removed, err := child.DiscardUnansweredChildTurn("accepted"); !removed || err != nil {
		t.Fatal(removed, err)
	}
	if err := child.Close(); err != nil {
		t.Fatal(err)
	}
	child, err = parent.OpenChild("reviewer")
	if err != nil {
		t.Fatal(err)
	}
	defer child.Close()
	evidence := child.ChildTaskEvidence("accepted")
	if !evidence.Found || evidence.Completed || child.ChildTaskEvidence("unstarted").Found || len(child.Messages()) != 0 {
		t.Fatal(evidence, child.Messages())
	}
	if err := child.BeginTurn(model.Message{Role: "user", ChildWorkID: "next", Content: "Start new work."}, "system", false); err != nil {
		t.Fatal(err)
	}
	if err := child.Append(model.Message{Role: "assistant", Calls: []model.Call{{ID: "read", Name: "read_file", Arguments: "{}"}}}); err != nil {
		t.Fatal(err)
	}
	if removed, err := child.DiscardUnansweredChildTurn("next"); removed || err != nil || len(child.Messages()) != 2 {
		t.Fatal(removed, err, child.Messages())
	}
}

func TestInterruptedChildReportEvidence(t *testing.T) {
	s := NewEphemeral(t.TempDir())
	s.state.Messages = []model.Message{
		{Role: "user", ChildWorkID: "older"}, {Role: "assistant", Calls: []model.Call{{ID: "unrelated"}}}, {Role: "assistant", Content: "Old reply."},
		{Role: "user", ChildWorkID: "active"}, {Role: "assistant", Calls: []model.Call{{ID: "changed"}}}, {Role: "tool", ToolCallID: "changed", InterruptedReply: "I updated the test."},
	}
	s.state.Operations = []Operation{
		{Call: model.Call{ID: "unrelated"}, Edit: &model.Edit{Path: "earlier.go"}},
		{Call: model.Call{ID: "changed"}, Edit: &model.Edit{Path: "test.go"}},
	}
	active := s.ChildTaskEvidence("active")
	if !active.Found || active.Completed || active.EndedOutput("", "What it had written") != "\n\nWhat it had written:\nI updated the test.\n\nFiles it changed before it ended: test.go" {
		t.Fatal(active)
	}
	if older := s.ChildTaskEvidence("older"); !older.Found || !older.Completed || older.Reply != "Old reply." {
		t.Fatal(older)
	}
	if s.ChildTaskEvidence("queued").Found {
		t.Fatal("queued work looked started")
	}
}

func TestAgentRosterReadsActiveWriter(t *testing.T) {
	parent := newSession(t, t.TempDir(), t.TempDir())
	idle, err := parent.OpenChild("idle")
	requireOK(t, err)
	requireOK(t, idle.Close())
	writer, err := parent.OpenChild("writer")
	requireOK(t, err)
	defer writer.Close()
	requireOK(t, writer.TrackLive("example"))
	requireOK(t, writer.BeginTurn(model.Message{Role: "user", Content: "child prompt"}, "", false))
	requireOK(t, writer.SetWorking(true))
	rows := parent.AgentRoster()
	if len(rows) != 2 || rows[0].Name != "idle" || rows[1].ID != writer.ID() || rows[1].State != "working" {
		t.Fatal(rows)
	}
	stamp, msgs, _, err := rows[1].Transcript(nil)
	requireOK(t, err)
	if len(msgs) != 1 || msgs[0].Content != "child prompt" {
		t.Fatal(msgs)
	}
	same, msgs, _, err := rows[1].Transcript(stamp)
	requireOK(t, err)
	if same != stamp || msgs != nil {
		t.Fatal("unchanged transcript was reloaded")
	}
	requireOK(t, writer.AppendReply(model.Message{Role: "assistant", Content: "finished", TurnSummary: &model.TurnSummary{CompletedMS: 123}}))
	_, msgs, _, err = rows[1].Transcript(stamp)
	requireOK(t, err)
	if len(msgs) != 2 || msgs[1].Content != "finished" {
		t.Fatal(msgs)
	}
	labels := rows[1].DisplayLabels(AgentDisplayLabels{})
	if labels.LastReplyMS != 123 || labels.Purpose != "child prompt" || labels.info == nil {
		t.Fatal(labels)
	}
	if same := rows[1].DisplayLabels(labels); same.info != labels.info {
		t.Fatal("unchanged search labels were reloaded")
	}
	_, _, err = writer.Rename("Parser review")
	requireOK(t, err)
	labels = rows[1].DisplayLabels(labels)
	if labels.LastReplyMS != 123 || labels.Title != "Parser review" || labels.Purpose != "child prompt" {
		t.Fatal(labels)
	}
}

func TestChildReportOutcomeTable(t *testing.T) {
	for _, rule := range []string{"final", "every_turn", "never"} {
		for _, user := range []bool{false, true} {
			for _, end := range []string{"completed", "cancelled", "failed", "lost", "interrupted"} {
				failure := end == "failed" || end == "interrupted" || end == "lost"
				want := failure || rule == "every_turn" || !user && rule == "final"
				got := (ChildWork{Report: rule}).TurnReport(ChildTask{UserStarted: user}, end, "evidence").Message(false)
				if (got != "") != want {
					t.Fatalf("rule=%s user=%t outcome=%s report=%q", rule, user, end, got)
				}
			}
		}
	}
}

func TestParentMessageQueueAndTypedInputBounds(t *testing.T) {
	s := NewEphemeral(t.TempDir())
	for i := 0; i < 64; i++ {
		queued, err := s.PostChildMessage(ChildMessageHeader + "message")
		if err != nil || !queued {
			t.Fatal(i, err)
		}
	}
	if _, err := s.PostChildMessage(ChildMessageHeader + "overflow"); err != ErrParentQueueFull {
		t.Fatal(err)
	}
	if len(s.PendingChildReports()) != 64 {
		t.Fatal("overflow changed mailbox")
	}
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	check(s.BeginTurn(model.Message{Role: "user", Content: "initial"}, "", false))
	for _, line := range []string{"1", "2", "3", "4", "5", "6", "7", "8", strings.Repeat("a", 2047) + "é"} {
		check(s.Append(model.Message{Role: "steering", Content: line}))
	}
	check(s.Append(model.Message{Role: "steering", ChildMail: true, Content: "child-generated"}))
	direct, lines := s.ChildMessageInput(true)
	if !direct || len(lines) != 8 || lines[0] != "2" || lines[7] != strings.Repeat("a", 2047) {
		t.Fatal(direct, lines)
	}
}

func TestNewestTurnEndMSDoesNotReuseEarlierReply(t *testing.T) {
	s := NewEphemeral(t.TempDir())
	s.state.Messages = []model.Message{{Role: "assistant", TurnSummary: &model.TurnSummary{CompletedMS: 450}}}
	if got := s.NewestTurnEndMS(); got != 450 {
		t.Fatalf("completed turn ended at %d", got)
	}
	s.state.Messages = append(s.state.Messages, model.Message{Role: "user", Content: "Try again"})
	if got := s.NewestTurnEndMS(); got != 0 {
		t.Fatalf("unfinished turn inherited %d", got)
	}
	requireOK(t, s.InterruptTurn("partial", &model.TurnSummary{CompletedMS: 900}))
	if got := s.NewestTurnEndMS(); got != 0 {
		t.Fatalf("interrupted turn supplied %d", got)
	}
}

func TestWaitingChildrenCountsDistinctOpenHelpers(t *testing.T) {
	s := NewEphemeral(t.TempDir())
	lead := ChildTask{Agent: "lead", ChildID: "lead-id"}
	helper := ChildTask{Agent: "helper", ChildID: "helper-id"}
	closed := ChildTask{Agent: "closed", ChildID: "former-id"}
	s.state.Children = map[string]string{"lead": lead.ChildID, "helper": helper.ChildID, "closed": "new-id"}
	s.state.ChildTasks = []ChildTask{lead, {ChildID: "host-id", RecoveredChildren: true}}
	s.state.ChildReports = []string{
		lead.Report("completed", "First result").Message(false), helper.Report("completed", "Another result").Message(false),
		lead.Report("completed", "Later result").Message(false), closed.Report("completed", "Already closed").Message(false),
		ChildMessageHeader + "Ordinary mail",
	}
	if got := s.WaitingChildren(map[string]bool{lead.ChildID: true}); got != 2 {
		t.Fatalf("counted %d waiting helpers, want 2", got)
	}
}

func TestFeedbackDeliverySurvivesResume(t *testing.T) {
	parent := newSession(t, t.TempDir(), t.TempDir())
	child, err := parent.OpenChild("worker")
	requireOK(t, err)
	requireOK(t, child.BeginTurn(model.Message{Role: "user", Content: "Read the notes", ChildWorkID: "work"}, "system", false))
	delivery, err := child.PostParentFeedback("work", "message", "Check the last line", "")
	requireOK(t, err)
	if delivery != "queued" || child.FeedbackDelivery("message") != "queued" {
		t.Fatal(delivery)
	}
	_, cancel, err := child.StartRequest(context.Background(), "")
	requireOK(t, err)
	cancel()
	if got := child.FeedbackDelivery("message"); got != "applied" {
		t.Fatal(got)
	}
	requireOK(t, child.Close())
	for id, want := range map[string]string{"message": "applied", "other": "not_applied"} {
		got, err := parent.SavedFeedbackDelivery("worker", id)
		requireOK(t, err)
		if got != want {
			t.Fatal(id, got)
		}
	}
}

func TestReplayChildIDFromLegacyReceipt(t *testing.T) {
	parent, err := Open(t.TempDir(), t.TempDir(), false)
	requireOK(t, err)
	defer parent.Close()
	child, err := parent.OpenChild("reader")
	requireOK(t, err)
	op := Operation{Call: model.Call{ID: "inspect"}}
	requireOK(t, child.BeginTurn(model.Message{Role: "user", Content: "Inspect", ChildWorkID: op.Call.ID}, "system", false))
	requireOK(t, child.Append(model.Message{Role: "assistant", Content: "Done"}))
	requireOK(t, child.Close())
	requireOK(t, parent.ArchiveChild("reader"))
	if got := parent.ReplayChildID("reader", op); got != child.ID() {
		t.Fatalf("archived child = %q, want %q", got, child.ID())
	}
	replacement, err := parent.OpenChild("reader")
	requireOK(t, err)
	requireOK(t, replacement.Close())
	if got := parent.ReplayChildID("reader", op); got != "" {
		t.Fatalf("attributed old receipt to %q", got)
	}
	op.ChildSessionID = child.ID()
	if got := parent.ReplayChildID("reader", op); got != child.ID() {
		t.Fatalf("recorded child = %q, want %q", got, child.ID())
	}
}

func TestNestedUndoSurvivesWorkerReopenButNotArchive(t *testing.T) {
	parent := newSession(t, t.TempDir(), t.TempDir())
	lead, err := parent.OpenChild("lead")
	requireOK(t, err)
	writer, err := lead.OpenChild("writer")
	requireOK(t, err)
	for _, id := range []string{"first", "second"} {
		call := model.Call{ID: id, Name: "write_file", Arguments: `{"path":"example"}`}
		requireOK(t, writer.Append(model.Message{Role: "user", Content: id}))
		requireOK(t, writer.Append(model.Message{Role: "assistant", Calls: []model.Call{call}}))
		requireOK(t, writer.StartAt(call, "allowed", "/example", ""))
		requireOK(t, writer.Finish(id, "completed", "done", &model.Edit{Path: "example", Before: id, After: "edited"}))
		requireOK(t, writer.Append(model.Message{Role: "assistant", Content: "done"}))
	}
	requireOK(t, writer.Close())
	requireOK(t, lead.Close())
	lead, err = parent.OpenChild("lead")
	requireOK(t, err)
	defer lead.Close()
	if _, _, ok := lead.PopUndo(); ok {
		t.Fatal("lead took a descendant's undo entry")
	}
	writer, err = lead.OpenChild("writer")
	requireOK(t, err)
	if target, edit, ok := writer.PopUndo(); !ok || target != "/example" || edit.Before != "second" {
		t.Fatalf("unexpected undo entry %q %+v %v", target, edit, ok)
	}
	requireOK(t, writer.Close())
	requireOK(t, lead.ArchiveChild("writer"))
	replacement, err := lead.OpenChild("writer")
	requireOK(t, err)
	defer replacement.Close()
	if _, _, ok := replacement.PopUndo(); ok {
		t.Fatal("replacement inherited archived edits")
	}
}
