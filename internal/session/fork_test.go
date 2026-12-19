package session

import (
	"bytes"
	"os"
	"testing"

	"gx/internal/model"
)

func TestForkLiveOnlyCompletedHistory(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	src, err := Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	for _, m := range []model.Message{{Role: "user", Content: "first"}, {Role: "assistant", Content: "done"}, {Role: "user", Content: "work in progress"}} {
		if err := src.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	result, err := Fork(root, repo, "last")
	if err != nil {
		t.Fatal(err)
	}
	if result.SourceID != src.ID() || result.ForkID == src.ID() || result.Turns != 1 {
		t.Fatal(result)
	}
	dst, err := OpenID(root, repo, result.ForkID)
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	if got := dst.Messages(); len(got) != 2 || got[1].Content != "done" {
		t.Fatal(got)
	}
	if err := dst.Append(model.Message{Role: "user", Content: "independent"}); err != nil {
		t.Fatal(err)
	}
	if got := src.Messages(); len(got) != 3 || got[2].Content != "work in progress" {
		t.Fatal(got)
	}
}

func TestForkBeforeRestoresImageDraftAndCutsLedger(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	source, err := Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	defer source.Close()
	image := model.Image{Name: "sketch.png", MediaType: "image/png", Base64: "data"}
	for _, id := range []string{"first", "second"} {
		prompt := model.Message{Role: "user", Content: id}
		if id == "second" {
			prompt.Images = []model.Image{image}
		}
		call := model.Call{ID: id, Name: "read_file", Arguments: `{"path":"file"}`}
		for _, m := range []model.Message{prompt, {Role: "assistant", Calls: []model.Call{call}}} {
			if err = source.Append(m); err != nil {
				t.Fatal(err)
			}
		}
		if err = source.Start(call, "allowed"); err != nil {
			t.Fatal(err)
		}
		if err = source.Finish(call.ID, "success", "contents", nil); err != nil {
			t.Fatal(err)
		}
		if err = source.Append(model.Message{Role: "assistant", Content: "finished " + id}); err != nil {
			t.Fatal(err)
		}
	}
	fork, draft, err := source.ForkBefore(root, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer fork.Close()
	if draft.Content != "second" || len(draft.Images) != 1 || draft.Images[0] != image {
		t.Fatal(draft)
	}
	ops := fork.Operations()
	if len(ops) != 1 || ops[0].Call.ID != "first" || len(source.Operations()) != 2 {
		t.Fatal(ops)
	}
	first, _, err := source.ForkBefore(root, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	if len(first.Messages()) != 0 || len(first.Operations()) != 0 {
		t.Fatal("first-prompt fork retained history")
	}
}

func TestInteractiveForkInheritsLaunchEffortUntilRestart(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	source, err := Open(root, repo, false)
	requireOK(t, err)
	defer source.Close()
	requireOK(t, source.SetEffort("low"))
	source.SetLaunchEffort("medium")
	requireOK(t, source.Append(model.Message{Role: "user", Content: "fork here"}))

	fork, _, err := source.ForkBefore(root, 0)
	requireOK(t, err)
	id := fork.ID()
	if got := fork.ReasoningEffort(); got != "medium" {
		t.Fatalf("fork effort = %q, want medium", got)
	}
	requireOK(t, fork.Close())
	reopened, err := OpenID(root, repo, id)
	requireOK(t, err)
	defer reopened.Close()
	if got := reopened.ReasoningEffort(); got != "low" {
		t.Fatalf("reopened fork effort = %q, want low", got)
	}
}

func TestForkReboundInterruptedSessionAfterCheckoutRemoval(t *testing.T) {
	root, origin, moved, caller := t.TempDir(), t.TempDir(), t.TempDir(), t.TempDir()
	source := newSession(t, root, origin)
	origin = source.state.Repository
	requireOK(t, source.Append(model.Message{Role: "user", Content: "first"}))
	requireOK(t, source.Append(model.Message{Role: "assistant", Content: "answer"}))
	requireOK(t, source.Append(model.Message{Role: "user", Content: "second"}))
	requireOK(t, source.MarkInterrupted("partial answer"))
	requireOK(t, source.Close())
	rebound, err := OpenID(root, moved, source.ID())
	requireOK(t, err)
	moved = rebound.state.workspace()
	requireOK(t, rebound.Close())
	before, err := os.ReadFile(source.path)
	requireOK(t, err)
	requireOK(t, os.Remove(origin))
	requireOK(t, os.Remove(moved))

	fork, err := ForkID(root, caller, source.ID())
	requireOK(t, err)
	if fork.Turns != 2 || fork.Repository != moved {
		t.Fatal(fork)
	}
	recovered, err := Recover(root, caller, source.ID())
	requireOK(t, err)
	for id, want := range map[string]string{fork.ForkID: moved, recovered.RecoveredID: origin} {
		saved, err := readSnapshot(root, caller, id)
		requireOK(t, err)
		if saved.Repository != want || saved.workspace() != want {
			t.Fatalf("copy %s: origin %s, workspace %s", id, saved.Repository, saved.workspace())
		}
		detail, err := Inspect(root, caller, id, 0)
		requireOK(t, err)
		if detail.Total != 2 || detail.History[1].Kind != "interrupted" || detail.History[1].User.Text != "second" || detail.History[1].Assistant == nil || *detail.History[1].Assistant != "partial answer" {
			t.Fatal(detail)
		}
		resumed, err := OpenID(root, caller, id)
		requireOK(t, err)
		history := resumed.ContextMessages()
		if last := history[len(history)-1]; last.Role != "assistant" || last.Content != "partial answer" {
			t.Fatal(history)
		}
		requireOK(t, resumed.Close())
	}
	after, err := os.ReadFile(source.path)
	requireOK(t, err)
	if !bytes.Equal(after, before) {
		t.Fatal("copying changed source snapshot")
	}
}

func TestForkCopiesChildAtParentTurnBoundary(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	parent := newSession(t, root, repo)
	appendText := func(s *Session, role, text string) {
		t.Helper()
		if err := s.Append(model.Message{Role: role, Content: text}); err != nil {
			t.Fatal(err)
		}
	}
	appendText(parent, "user", "delegate")
	child, err := parent.OpenChild("reviewer")
	if err != nil {
		t.Fatal(err)
	}
	defer child.Close()
	appendText(child, "user", "first review")
	appendText(child, "assistant", "done")
	appendText(parent, "assistant", "finished")
	appendText(parent, "user", "second request")
	appendText(child, "user", "later review")
	appendText(child, "assistant", "later answer")
	if err := parent.ArchiveChild("reviewer"); err != nil {
		t.Fatal(err)
	}
	later, err := parent.OpenChild("later")
	if err != nil {
		t.Fatal(err)
	}
	defer later.Close()
	result, err := Fork(root, repo, parent.ID())
	if err != nil || result.CopiedAgents != 1 {
		t.Fatal(result, err)
	}
	dst, err := OpenID(root, repo, result.ForkID)
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	if dst.ChildID("later") != "" || dst.ChildID("reviewer") == child.ID() {
		t.Fatal(dst.OpenChildNames())
	}
	copied, err := dst.OpenChild("reviewer")
	if err != nil {
		t.Fatal(err)
	}
	defer copied.Close()
	if got := copied.Messages(); len(got) != 2 || got[1].Content != "done" {
		t.Fatal(got)
	}
	appendText(copied, "user", "continue independently")
	if len(child.Messages()) != 4 {
		t.Fatal(child.Messages())
	}
}

func TestForkWorkingChildOwnsHistoryAndOwesNoReport(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	parent := newSession(t, root, repo)
	child, err := parent.OpenChild("helper")
	if err != nil {
		t.Fatal(err)
	}
	defer child.Close()
	img := model.Image{MediaType: "image/gif", Base64: "R0lGODlhAQABAA=="}
	handle, err := child.storeToolImage(img)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []model.Message{{Role: "user", Content: "check"}, {Role: "tool", Content: "image", ToolImageHandle: handle}, {Role: "assistant", Content: "done"}, {Role: "user", Content: "still running"}} {
		if err := child.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	task := ChildTask{ChildID: child.ID(), Agent: "helper", WorkID: "open", UserStarted: true}
	if err := parent.BeginChildPrompt(task); err != nil {
		t.Fatal(err)
	}
	for _, m := range []model.Message{{Role: "user", Content: "delegate"}, {Role: "assistant", Content: "waiting"}, {Role: "user", Content: "next"}} {
		if err := parent.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	dst, _, err := parent.ForkBefore(root, 1)
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	c, err := dst.OpenChild("helper")
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if c.ID() == child.ID() || c.CurrentChildWork().Outcome != "cancelled" || len(c.Messages()) != 3 || len(dst.PendingChildReports())+len(dst.PendingChildTasks()) != 0 {
		t.Fatal(c.CurrentChildWork(), c.Messages())
	}
	if images, err := c.loadToolImages(handle); err != nil || len(images) != 1 || images[0].Base64 != img.Base64 {
		t.Fatal(images, err)
	}
	if len(parent.PendingChildTasks()) != 1 {
		t.Fatal(parent.PendingChildTasks())
	}
}

func TestLiveForkCatalogFollowsFinishedTurns(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	s, err := Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	check := func(id, title, language string, turns int) {
		t.Helper()
		page, err := SavedPage(root, repo, false, 100, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, row := range page.Sessions {
			if row.ID == id {
				if row.Title != title || row.Turns != turns || row.Language != language || row.Preview != nil {
					t.Fatalf("unexpected summary: %+v", row)
				}
				return
			}
		}
		t.Fatal("missing session", id)
	}
	requireOK(t, s.BeginTurn(model.Message{Role: "user", Content: "fix tests"}, "", false))
	check(s.ID(), "Untitled session", "und-Latn", 1)
	fork, err := ForkID(root, repo, s.ID())
	if err != nil {
		t.Fatal(err)
	}
	check(fork.ForkID, "Untitled session", "und-Latn", 1)
	detail, err := Inspect(root, repo, fork.ForkID, 1)
	if err != nil || fork.Turns != 0 || len(detail.History) != 0 {
		t.Fatal(detail, err)
	}
	requireOK(t, s.MarkInterrupted(""))
	requireOK(t, s.BeginTurn(model.Message{Role: "user", Content: "你好世界"}, "", false))
	check(s.ID(), "fix tests", "und-Latn", 1)
	second, err := ForkID(root, repo, s.ID())
	if err != nil {
		t.Fatal(err)
	}
	check(second.ForkID, "fix tests (fork)", "und-Latn", 1)
	requireOK(t, s.MarkInterrupted(""))
	check(s.ID(), "fix tests", "und-Hani", 2)
	third, err := ForkID(root, repo, s.ID())
	if err != nil {
		t.Fatal(err)
	}
	check(third.ForkID, "fix tests (fork)", "und-Latn", 2)
	check(fork.ForkID, "Untitled session", "und-Latn", 1)
}
