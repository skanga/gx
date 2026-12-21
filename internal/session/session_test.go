package session

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"gx/internal/filelock"
	"gx/internal/testutil"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"gx/internal/model"
)

func newSession(t *testing.T, root, repo string) *Session {
	t.Helper()
	s, err := Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}
func requireOK(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Port of the latest-session discovery and surviving transcript behavior in
// fx/tests/e2e/session-recovery.test.ts. gx uses atomic snapshot replacement.
func TestNewSessionID(t *testing.T) {
	for i := 0; i < 4096; i++ {
		id, err := newSessionID()
		if err != nil || len(id) != 12 || id[0] == '-' || !validID(id) {
			t.Fatalf("generated session ID %q: %v", id, err)
		}
	}
}

func TestLatestByRepository(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	first := newSession(t, root, repo)
	requireOK(t, first.Append(model.Message{Role: "user", Content: "previous conversation"}))
	requireOK(t, first.saveAt(first.state, 1_000_000))
	second := newSession(t, root, repo)
	newSession(t, root, t.TempDir())
	requireOK(t, second.Append(model.Message{Role: "user", Content: "日本語"}))
	if _, err := OpenID(root, repo, second.ID()); !errors.Is(err, filelock.ErrBusy) {
		t.Fatal("expected busy session", err)
	}
	if _, err := Open(root, repo, true); !errors.Is(err, filelock.ErrBusy) {
		t.Fatal("last session already open", err)
	}
	ids, err := List(root, repo)
	requireOK(t, err)
	if !reflect.DeepEqual(ids, []string{second.ID(), first.ID()}) {
		t.Fatal(ids)
	}
	requireOK(t, second.Close())
	resumed, err := Open(root, repo, true)
	requireOK(t, err)
	defer resumed.Close()
	if resumed.ID() != second.ID() || resumed.Messages()[0].Content != "日本語" {
		t.Fatal("did not restore latest turn")
	}
	if _, err = OpenID(root, repo, "../../escape"); err == nil {
		t.Fatal("accepted path as id")
	}
}

func TestResumeLastSkipsUnreadableSession(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	s := newSession(t, root, repo)
	requireOK(t, s.Append(model.Message{Role: "user", Content: "resume me"}))
	requireOK(t, s.Close())
	bad := filepath.Join(filepath.Dir(s.path), strings.Repeat("f", 32)+".json")
	requireOK(t, os.WriteFile(bad, []byte("{"), 0600))
	resumed, err := Open(root, repo, true)
	requireOK(t, err)
	if resumed.ID() != s.ID() {
		t.Fatalf("resumed %s, want %s", resumed.ID(), s.ID())
	}
	requireOK(t, resumed.Close())
	requireOK(t, os.Remove(s.path))
	for _, workspace := range []string{repo, t.TempDir()} {
		if _, err := Open(root, workspace, true); !errors.Is(err, ErrNoReadableSessions) {
			t.Fatalf("resume with unreadable history returned %v", err)
		}
	}
}

func TestPromptTimesSurviveResumeAndStayOutOfModelContext(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	s := newSession(t, root, repo)
	requireOK(t, s.BeginTurn(model.Message{Role: "user", Content: "start"}, "", true))
	requireOK(t, s.QueueSteering("change direction", nil, ""))
	queued := s.state.PendingSteering[0].SentAtMS
	_, cancel, err := s.StartRequest(context.Background(), "")
	requireOK(t, err)
	cancel()
	requireOK(t, s.AppendReply(model.Message{Role: "assistant", Content: "done"}))
	before := s.Messages()
	requireOK(t, s.Close())
	resumed, err := OpenID(root, repo, s.ID())
	requireOK(t, err)
	defer resumed.Close()
	got := resumed.Messages()
	if len(got) != 3 || queued == 0 || got[0].SentAtMS == 0 || got[0].SentAtMS != before[0].SentAtMS || got[1].SentAtMS != queued || got[2].SentAtMS != 0 {
		t.Fatalf("unexpected saved prompt times: %+v", got)
	}
	for _, msg := range resumed.ContextMessages() {
		if msg.SentAtMS != 0 {
			t.Errorf("provider received prompt time on %s", msg.Role)
		}
	}
}

func TestFinishAndSkipAreDurable(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	s := newSession(t, root, repo)
	done := model.Call{ID: "done", Name: "read"}
	held := model.Call{ID: "held", Name: "shell"}
	requireOK(t, s.Append(model.Message{Role: "assistant", Calls: []model.Call{done, held}}))
	requireOK(t, s.Start(done, "auto allowed"))
	requireOK(t, s.Finish(done.ID, "completed", "yes", nil))
	requireOK(t, s.Skip(held, "denied", "declined"))
	if err := s.Start(done, "auto"); err == nil {
		t.Fatal("accepted duplicate operation")
	}
	if err := s.Append(model.Message{Role: "assistant", Calls: []model.Call{done}}); err == nil {
		t.Fatal("persisted an assistant message with a reused call ID")
	}
	requireOK(t, s.Close())
	s, err := Open(root, repo, true)
	requireOK(t, err)
	defer s.Close()
	ops := s.Operations()
	if len(ops) != 2 || ops[0].Result != "yes" || ops[1].Approval != "declined" || ops[1].Status != "denied" {
		t.Fatal(ops)
	}
	if ops[0].StartedAtMS <= 0 || ops[0].FinishedAtMS < ops[0].StartedAtMS || ops[1].StartedAtMS <= 0 || ops[1].StartedAtMS != ops[1].FinishedAtMS {
		t.Fatalf("missing or invalid tool timestamps: %+v", ops)
	}
	if got := s.Messages(); len(got) != 3 || got[2].ToolCallID != held.ID {
		t.Fatal(got)
	}
}

// An observable command side effect survives loss of the process, including
// an incomplete next snapshot. Recovery never starts a child to replay it.
func TestCrashDuringOperation(t *testing.T) {
	if root := os.Getenv("GX_TEST_CRASH_STORAGE"); root != "" {
		repo := os.Getenv("GX_TEST_CRASH_REPO")
		s := newSession(t, root, repo)
		started := model.Call{ID: "started", Name: "shell", Arguments: `{"command":"append x"}`}
		unstarted := model.Call{ID: "unstarted", Name: "shell"}
		requireOK(t, s.Append(model.Message{Role: "user", Content: "run a command"}))
		requireOK(t, s.Append(model.Message{Role: "assistant", Calls: []model.Call{started, unstarted}}))
		requireOK(t, s.Start(started, "user approved"))
		f, err := os.OpenFile(filepath.Join(repo, "side-effect"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
		requireOK(t, err)
		_, err = f.WriteString("x")
		requireOK(t, err)
		requireOK(t, f.Close())
		requireOK(t, os.WriteFile(filepath.Join(filepath.Dir(s.path), ".saving-partial"), []byte(`{"Messages":[`), 0600))
		os.Exit(37)
	}
	root, repo := t.TempDir(), t.TempDir()
	child := exec.Command(os.Args[0], "-test.run=^TestCrashDuringOperation$")
	child.Env = append(os.Environ(), "GX_TEST_CRASH_STORAGE="+root, "GX_TEST_CRASH_REPO="+repo)
	output, err := child.CombinedOutput()
	if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != 37 {
		t.Fatalf("child: %v %s", err, output)
	}
	for attempt := 0; attempt < 2; attempt++ {
		s, err := Open(root, repo, true)
		requireOK(t, err)
		got := s.Operations()
		if len(got) != 2 || got[0].Status != "uncertain" || got[0].Approval != "user approved" || got[1].Status != "cancelled" {
			t.Fatal(got)
		}
		if messages := s.Messages(); len(messages) != 4 || messages[2].ToolCallID != "started" || messages[3].ToolCallID != "unstarted" {
			t.Fatal(messages)
		}
		requireOK(t, s.Close())
	}
	b, err := os.ReadFile(filepath.Join(repo, "side-effect"))
	requireOK(t, err)
	if string(b) != "x" {
		t.Fatal("unexpected repeat", string(b))
	}
}

func TestDiffFromDurableEdits(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	s := newSession(t, root, repo)
	edits := []model.Edit{
		{Path: "fix", Before: "bug\nmy note\n", After: "first\nmy note\n"},
		{Path: "added", Created: true, After: "new\n"},
		{Path: "fix", Before: "first\nmy note\n", After: "fixed\nmy note\n"},
		{Path: "fix", Before: "fixed\nuser changed the note\n", After: "final\nuser changed the note\n"},
	}
	for i, e := range edits {
		id := fmt.Sprint(i)
		requireOK(t, s.Start(model.Call{ID: id, Name: "edit"}, "approved"))
		requireOK(t, s.Finish(id, "completed", "ok", &e))
	}
	requireOK(t, s.Start(model.Call{ID: "last", Name: "shell", Arguments: "go test"}, "auto"))
	requireOK(t, s.Finish("last", "cancelled", "interrupted", nil))
	requireOK(t, s.Close())
	s, err := Open(root, repo, true)
	requireOK(t, err)
	defer s.Close()
	got := s.Diff()
	for _, want := range []string{"-bug\n", "+fixed\n", "-fixed\n", "+final\n", "--- /dev/null\n", "+++ b/added\n", "+new\n", "Shell activity", "go test"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %s", want, got)
		}
	}
	for _, wrong := range []string{"first", "+my note", "-my note", "+user changed", "-user changed"} {
		if strings.Contains(got, wrong) {
			t.Errorf("misattributed %q in %s", wrong, got)
		}
	}
}

func TestUnusedAndLegacyEmptySessionsDoNotHideHistory(t *testing.T) {
	parent, repo := t.TempDir(), t.TempDir()
	root := filepath.Join(parent, "state")
	ids, err := List(root, repo)
	requireOK(t, err)
	if len(ids) != 0 {
		t.Fatal(ids)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("list created storage", err)
	}
	s := newSession(t, root, repo)
	requireOK(t, s.Append(model.Message{Role: "user", Content: "keep this"}))
	requireOK(t, s.Close())
	empty := newSession(t, root, repo)
	requireOK(t, empty.Close())
	if _, err := os.Stat(empty.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("saved a blank snapshot", err)
	}

	// The original GX snapshot format predates activity timestamps.
	dir, _, err := location(root, repo)
	requireOK(t, err)
	legacyPath := filepath.Join(dir, strings.Repeat("0", 32)+".json")
	legacy, err := json.Marshal(map[string]any{"Version": 1, "Repository": repo, "Messages": []model.Message{}, "Operations": nil})
	requireOK(t, err)
	requireOK(t, os.WriteFile(legacyPath, legacy, 0600))
	before, err := os.Stat(s.path)
	requireOK(t, err)
	ids, err = List(root, repo)
	requireOK(t, err)
	after, err := os.Stat(s.path)
	requireOK(t, err)
	if !reflect.DeepEqual(ids, []string{s.ID()}) || !before.ModTime().Equal(after.ModTime()) {
		t.Fatal(ids)
	}
	resumed, err := Open(root, repo, true)
	requireOK(t, err)
	defer resumed.Close()
	if resumed.ID() != s.ID() {
		t.Fatal(resumed.ID())
	}
}

func TestConcurrentWriterAndListing(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	first := newSession(t, root, repo)
	second := newSession(t, root, repo)
	msg := model.Message{Role: "user", Content: "turn"}
	requireOK(t, first.Append(msg))
	requireOK(t, second.Append(msg))
	done := make(chan error, 1)
	go func() {
		for i := 0; i < 10; i++ {
			if err := first.Append(msg); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for i := 0; i < 10; i++ {
		ids, err := List(root, repo)
		requireOK(t, err)
		if len(ids) != 2 || ids[0] == ids[1] {
			t.Fatal(ids)
		}
	}
	requireOK(t, <-done)
	requireOK(t, second.Append(msg))
	ids, err := List(root, repo)
	requireOK(t, err)
	if ids[0] != second.ID() {
		t.Fatal(ids)
	}
}

func TestRecoverPendingInProcess(t *testing.T) {
	s := newSession(t, t.TempDir(), t.TempDir())
	call := model.Call{ID: "retry", Name: "shell"}
	second := model.Call{ID: "unused", Name: "shell"}
	requireOK(t, s.Append(model.Message{Role: "assistant", Calls: []model.Call{call, second}}))
	requireOK(t, s.StartAt(call, "user confirmed", "/workspace", "first"))
	requireOK(t, s.RecoverPending())
	requireOK(t, s.RecoverPending())
	ops := s.Operations()
	if len(ops) != 2 || ops[0].Status != "uncertain" || ops[0].Target != "/workspace" || ops[0].RepeatOf != "first" || ops[1].Status != "cancelled" {
		t.Fatal(ops)
	}
}

func TestReopenedTurnIdentifiesOnlyAmbiguousCalls(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	s := newSession(t, root, repo)
	requireOK(t, s.BeginTurn(model.Message{Role: "user", Content: "check files"}, "system", false))
	done := model.Call{ID: "done", Name: "read_file", Arguments: `{"path":"first"}`}
	running := model.Call{ID: "running", Name: "read_file", Arguments: `{"path":"second"}`}
	queued := model.Call{ID: "queued", Name: "read_file", Arguments: `{"path":"third"}`}
	requireOK(t, s.Append(model.Message{Role: "assistant", Calls: []model.Call{done, running, queued}}))
	requireOK(t, s.Start(done, "allowed"))
	requireOK(t, s.Finish(done.ID, "completed", "first file", nil))
	requireOK(t, s.Start(running, "allowed"))
	requireOK(t, s.Close())
	reopened, err := OpenID(root, repo, s.ID())
	requireOK(t, err)
	defer reopened.Close()
	if got := reopened.AmbiguousCalls(); len(got) != 1 || got[0].Call != running || got[0].Result != unfinishedToolResult {
		t.Fatalf("ambiguous calls after reopen: %+v", got)
	}
	requireOK(t, reopened.Append(model.Message{Role: "assistant", Content: "checked"}))
	if got := reopened.AmbiguousCalls(); len(got) != 0 {
		t.Fatalf("already answered batch offered again: %+v", got)
	}
}

func TestRecoveryDecisionsSurviveAnotherInterruptedExecution(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	s := newSession(t, root, repo)
	calls := []model.Call{{ID: "retry", Name: "read_file"}, {ID: "keep", Name: "read_file"}}
	requireOK(t, s.BeginTurn(model.Message{Role: "user", Content: "check files"}, "system", false))
	requireOK(t, s.Append(model.Message{Role: "assistant", Calls: calls}))
	for _, call := range calls {
		requireOK(t, s.Start(call, "allowed"))
	}
	requireOK(t, s.RecoverPending())
	for _, ids := range [][]string{{"unknown"}, {"retry", "retry"}} {
		if err := s.ReplayAmbiguous(ids, func([]model.Call) error {
			t.Fatal("invalid recovery selection executed")
			return nil
		}); err == nil {
			t.Fatal("accepted invalid selection", ids)
		}
	}
	answered, err := s.AnswerAmbiguous([]string{"retry"})
	requireOK(t, err)
	if len(answered) != 1 || answered[0].Call.ID != "keep" {
		t.Fatal(answered)
	}
	requireOK(t, s.ReplayAmbiguous([]string{"retry"}, func(batch []model.Call) error {
		return s.Start(batch[0], "confirmed again")
	}))
	requireOK(t, s.Close())
	reopened, err := OpenID(root, repo, s.ID())
	requireOK(t, err)
	defer reopened.Close()
	if got := reopened.AmbiguousCalls(); len(got) != 1 || got[0].Call.ID != "retry" {
		t.Fatalf("after second interruption: %+v", got)
	}
	requireOK(t, reopened.ReplayAmbiguous([]string{"retry"}, func(batch []model.Call) error {
		return reopened.Skip(batch[0], "denied", "host denied")
	}))
	ops := reopened.Operations()
	if len(ops) != 2 || ops[0].Status != "denied" || ops[1].Status != "uncertain" {
		t.Fatal(ops)
	}
	var receipts []string
	for _, m := range reopened.Messages() {
		if m.Role == "tool" {
			receipts = append(receipts, m.Content)
		}
	}
	if !reflect.DeepEqual(receipts, []string{"host denied", unfinishedToolResult}) {
		t.Fatal(receipts)
	}
}

func TestResumeFromAnotherWorkspace(t *testing.T) {
	root, origin, destination := t.TempDir(), testutil.Workspace(t), testutil.Workspace(t)
	s := newSession(t, root, origin)
	requireOK(t, s.Append(model.Message{Role: "user", Content: "first question"}))
	requireOK(t, s.Append(model.Message{Role: "assistant", Content: "first answer"}))
	if _, err := OpenID(root, destination, s.ID()); !errors.Is(err, filelock.ErrBusy) {
		t.Fatalf("foreign resume while locked: %v", err)
	}
	requireOK(t, s.Close())
	r, err := OpenID(root, destination, s.ID())
	requireOK(t, err)
	defer r.Close()
	if got := r.Messages(); len(got) != 2 || got[1].Content != "first answer" {
		t.Fatal(got)
	}
	old, err := List(root, origin)
	requireOK(t, err)
	if len(old) != 0 {
		t.Fatal(old)
	}
	row, err := LatestSummary(root, destination)
	requireOK(t, err)
	if row.Workspace != destination || row.Origin != origin || row.ID != s.ID() {
		t.Fatal(row)
	}
	requireOK(t, r.Append(model.Message{Role: "user", Content: "next question"}))
	requireOK(t, r.Close())
	continued, err := Open(root, destination, true)
	requireOK(t, err)
	defer continued.Close()
	if continued.ID() != s.ID() || len(continued.Messages()) != 3 {
		t.Fatal(continued.Messages())
	}
}

func TestInteractiveContinuationFollowsWorkAcrossWorkspaces(t *testing.T) {
	root, origin, destination := t.TempDir(), t.TempDir(), t.TempDir()
	work := func(repo string, interactive bool) string {
		s := newSession(t, root, repo)
		requireOK(t, s.BeginTurn(model.Message{Role: "user", Content: "work"}, "instructions", interactive))
		requireOK(t, s.Append(model.Message{Role: "assistant", Content: "done"}))
		requireOK(t, s.Close())
		return s.ID()
	}
	expect := func(repo, id string) {
		t.Helper()
		got, err := RememberedSession(root, repo)
		requireOK(t, err)
		if got != id {
			t.Fatalf("continue in %s: got %s, want %s", repo, got, id)
		}
	}
	earlier := work(origin, true)
	latest := work(origin, true)
	destinationLatest := work(destination, true)
	work(destination, false)
	moved, err := OpenID(root, destination, latest)
	requireOK(t, err)
	expect(origin, earlier)
	expect(destination, destinationLatest)
	requireOK(t, moved.BeginTurn(model.Message{Role: "user", Content: "follow up"}, "instructions", true))
	expect(destination, latest)
	if HasInterruptedTurn(root, destination) {
		t.Fatal("a live owner should suppress the startup hint")
	}
	requireOK(t, moved.Close())
	if !HasInterruptedTurn(root, destination) || HasInterruptedTurn(root, origin) {
		t.Fatal("the startup hint should follow the moved session")
	}
	back, err := OpenID(root, origin, latest)
	requireOK(t, err)
	defer back.Close()
	expect(destination, destinationLatest)
	expect(origin, latest)
}

func TestLegacyContinuationFollowsSessionWhenRebound(t *testing.T) {
	root, origin, destination := t.TempDir(), testutil.Workspace(t), testutil.Workspace(t)
	// This bookmark format stored the old 32-character gx ID verbatim.
	bucket, canonical, err := location(root, origin)
	requireOK(t, err)
	requireOK(t, ensureDir(bucket))
	s, err := lockSession(bucket, canonical, "1234567890abcdef1234567890abcdef")
	requireOK(t, err)
	requireOK(t, s.Append(model.Message{Role: "user", Content: "legacy work"}))
	requireOK(t, s.Close())
	dir := filepath.Join(root, "continue")
	requireOK(t, os.Mkdir(dir, 0700))
	requireOK(t, os.WriteFile(filepath.Join(dir, repositoryKey(origin)), []byte(s.ID()), 0600))
	for _, repo := range []string{origin, destination} {
		if repo == destination {
			moved, err := OpenID(root, repo, s.ID())
			requireOK(t, err)
			requireOK(t, moved.Close())
		}
		got, err := RememberedSession(root, repo)
		requireOK(t, err)
		if got != s.ID() {
			t.Fatalf("got %s, want %s", got, s.ID())
		}
	}
}

func TestBrowsingKeepsSessionTimeAndOrder(t *testing.T) {
	root, repo, other := t.TempDir(), t.TempDir(), t.TempDir()
	older := newSession(t, root, repo)
	requireOK(t, older.Append(model.Message{Role: "user", Content: "earlier"}))
	requireOK(t, older.saveAt(older.state, 1_000_000))
	when := older.state.ActiveAt
	requireOK(t, older.Close())
	newer := newSession(t, root, repo)
	requireOK(t, newer.Append(model.Message{Role: "user", Content: "later"}))
	requireOK(t, newer.saveAt(newer.state, 2_000_000))
	requireOK(t, newer.Close())
	for _, workspace := range []string{repo, other, repo} {
		browsed, err := OpenID(root, workspace, older.ID())
		requireOK(t, err)
		_, _, err = browsed.Rename("title change")
		requireOK(t, err)
		requireOK(t, browsed.SetModel("chat", "updated-model"))
		if browsed.state.ActiveAt != when {
			t.Fatal("browsing changed the activity timestamp")
		}
		requireOK(t, browsed.Close())
		resumed, err := Open(root, repo, true)
		requireOK(t, err)
		if resumed.ID() != newer.ID() {
			t.Fatal("last selected the browsed session")
		}
		requireOK(t, resumed.Close())
	}
	worked, err := OpenID(root, repo, older.ID())
	requireOK(t, err)
	requireOK(t, worked.Append(model.Message{Role: "user", Content: "follow up"}))
	requireOK(t, worked.Close())
	last, err := LatestSummary(root, repo)
	requireOK(t, err)
	if last.ID != older.ID() {
		t.Fatal(last)
	}
}

func TestFileEvidenceOnlySuccessfulMutationsInvalidateEarlierReads(t *testing.T) {
	var execution TurnExecution
	for _, step := range []struct{ tool, path, status string }{
		{"read_file", "keep", "completed"},
		{"write_file", "keep", "error"},
		{"read_file", "updated", "completed"},
		{"write_file", "updated", "completed"},
		{"read_file", "updated", "completed"},
	} {
		args, err := json.Marshal(map[string]string{"path": step.path})
		requireOK(t, err)
		execution.recordFile(Operation{Call: model.Call{Name: step.tool, Arguments: string(args)}, Status: step.status})
	}
	for i, file := range execution.Files {
		if file.Stale != (i == 2) || file.FullFileView || (file.Status == "failure") != (i == 1) {
			t.Fatalf("file %d: %+v", i, file)
		}
	}
	if len(execution.Files) != 5 {
		t.Fatal(execution.Files)
	}
}

func TestUndoHistoryLimitAndFailedCalls(t *testing.T) {
	s := NewEphemeral(t.TempDir())
	for i := 0; i < 102; i++ {
		path := filepath.Join(s.state.Repository, fmt.Sprint(i))
		call := model.Call{ID: fmt.Sprint(i), Name: "edit_file"}
		if err := s.StartAt(call, "allowed", path, ""); err != nil {
			t.Fatal(err)
		}
		if err := s.Finish(call.ID, "completed", "ok", &model.Edit{Before: call.ID}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Start(model.Call{ID: "failed", Name: "write_file"}, "allowed"); err != nil {
		t.Fatal(err)
	}
	if err := s.Finish("failed", "error", "permission denied", nil); err != nil {
		t.Fatal(err)
	}
	for i := 101; i >= 2; i-- {
		path, edit, ok := s.PopUndo()
		if !ok || filepath.Base(path) != fmt.Sprint(i) || edit.Before != fmt.Sprint(i) {
			t.Fatalf("undo %d: %q %+v %t", i, path, edit, ok)
		}
	}
	if _, _, ok := s.PopUndo(); ok {
		t.Fatal("more than 100 entries")
	}
}

func TestResumeSessionFolder(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	s := newSession(t, root, repo)
	folder := filepath.Join(root, "session-files", s.ID())
	if _, err := os.Stat(folder); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unsaved folder: %v", err)
	}
	requireOK(t, s.Append(model.Message{Role: "user", Content: "saved"}))
	requireOK(t, s.Close())
	outside := filepath.Join(t.TempDir(), s.ID())
	requireOK(t, os.Mkdir(outside, 0700))
	invalid := []string{outside, filepath.Dir(folder), filepath.Join(folder, "nested"), s.path}
	link := filepath.Join(filepath.Dir(folder), strings.Repeat("b", 32))
	if err := os.Symlink(outside, link); err == nil {
		invalid = append(invalid, link)
	}
	for _, target := range invalid {
		opened, err := OpenID(root, repo, target)
		if opened != nil {
			opened.Close()
		}
		var rejected *InvalidSessionFolder
		if !errors.As(err, &rejected) {
			t.Fatalf("%q: %v", target, err)
		}
	}
	// Existing text-only snapshots predate the always-present folder.
	requireOK(t, os.Remove(folder))
	old, err := OpenID(root, repo, s.ID())
	requireOK(t, err)
	requireOK(t, old.Close())
	resumed, err := OpenID(root, repo, folder+string(os.PathSeparator))
	requireOK(t, err)
	defer resumed.Close()
	if resumed.ID() != s.ID() || resumed.Messages()[0].Content != "saved" {
		t.Fatal("lost saved conversation")
	}
}

func TestVisionReferencesAfterCompaction(t *testing.T) {
	s := newSession(t, t.TempDir(), t.TempDir())
	img := model.Image{MediaType: "image/png", Base64: "YQ=="}
	requireOK(t, s.Append(model.Message{Role: "user", Content: "old", Images: []model.Image{img}}))
	requireOK(t, s.AppendReply(model.Message{Role: "assistant", Content: "done"}))
	requireOK(t, s.BeginTurn(model.Message{Role: "user", Content: "continue", Images: []model.Image{img}}, "", true))
	requireOK(t, s.QueueSteering("update", []model.Image{img}, ""))
	_, cancel, err := s.StartRequest(context.Background(), "")
	requireOK(t, err)
	cancel()
	requireOK(t, s.SaveCheckpoint(0, 2, "done", CompactionFollowUp{}, ""))
	history := s.VisionContextMessages()
	var refs []int
	for _, m := range history {
		for _, im := range m.Images {
			refs = append(refs, im.ID)
			if im.ID == 1 && (m.Content != "continue" || im.Base64 != "") {
				t.Fatalf("misplaced archived image: %+v", m)
			}
		}
	}
	if !reflect.DeepEqual(refs, []int{2, 1, 3}) {
		t.Fatalf("projected references %v", refs)
	}
	if len(s.Messages()[2].Images) != 1 {
		t.Fatal("projection changed the session")
	}
}

func TestForegroundPromptQueueSurvivesResume(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	first := newSession(t, root, repo)
	task := ChildTask{Agent: "reviewer", WorkID: "work"}
	_, err := first.SaveChildReport(task, task.Report("completed", "ready"))
	requireOK(t, err)
	_, wake := first.WatchNextPrompt()
	image := model.Image{Name: "frame.png", MediaType: "image/png", Base64: "AQ=="}
	report := model.SkillLoadNotice{Summary: "requested skills", Details: "saved failure details"}
	_, err = first.QueueInput(model.Message{Content: "first", Images: []model.Image{image}, SkillContext: "skill context", SkillSpans: []model.SkillSpan{{Name: "skill"}}, SkillLoad: &report}, false)
	requireOK(t, err)
	select {
	case <-wake:
	default:
		t.Fatal("parent was not woken")
	}
	requireOK(t, first.QueueSteering("second", []model.Image{image}, ""))
	requireOK(t, first.Close())
	resumed, err := OpenID(root, repo, first.ID())
	requireOK(t, err)
	defer resumed.Close()
	for i, text := range []string{"first", "second"} {
		m, _ := resumed.WatchNextPrompt()
		if m == nil || m.Role != "user" || m.Content != text || len(m.Images) != 1 || m.Images[0].ID != i+1 {
			t.Fatal(i, m)
		}
		if i == 0 && (m.SkillContext != "skill context" || len(m.SkillSpans) != 1 || m.SkillLoad == nil || *m.SkillLoad != report) {
			t.Fatal(m)
		}
		requireOK(t, resumed.BeginQueuedTurn(*m, "system", true))
		requireOK(t, resumed.AppendReply(model.Message{Role: "assistant", Content: "done"}))
	}
	if m, _ := resumed.WatchNextPrompt(); m != nil {
		t.Fatal(m)
	}
}

func TestOpenRefusesLinkedSessionBucket(t *testing.T) {
	root, repo, target := t.TempDir(), t.TempDir(), t.TempDir()
	bucket, _, err := location(root, repo)
	requireOK(t, err)
	requireOK(t, os.MkdirAll(filepath.Dir(bucket), 0700))
	if err := os.Symlink(target, bucket); err != nil {
		t.Skip(err)
	}
	s, err := Open(root, repo, false)
	if s != nil {
		s.Close()
	}
	if !errors.Is(err, ErrUnsafeRecoveryPath) {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(target)
	requireOK(t, err)
	if len(entries) != 0 {
		t.Fatalf("unexpected session files: %v", entries)
	}
}

func TestApprovalFeedbackSurvivesInterruptedBatch(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	s := newSession(t, root, repo)
	requireOK(t, s.BeginTurn(model.Message{Role: "user", Content: "inspect"}, "system", true))
	calls := []model.Call{{ID: "one", Name: "read_file", Arguments: `{"path":"a"}`}, {ID: "two", Name: "read_file", Arguments: `{"path":"b"}`}}
	requireOK(t, s.Append(model.Message{Role: "assistant", Calls: calls}))
	requireOK(t, s.SaveApprovalFeedback("one", "read after both"))
	requireOK(t, s.Skip(calls[0], "denied", "denied"))
	if len(s.BatchApprovalFeedback()) != 0 {
		t.Fatal("feedback split a pending batch")
	}
	s.Close()
	restored, err := OpenID(root, repo, s.ID())
	requireOK(t, err)
	defer restored.Close()
	messages := restored.Messages()
	if len(messages) != 5 || messages[3].ToolCallID != "two" || messages[4].ApprovalFeedbackFor != "one" || messages[4].Content != "read after both" {
		t.Fatalf("recovered batch: %+v", messages)
	}
	requireOK(t, restored.Append(model.Message{Role: "assistant", Content: "recovered"}))
	detail, err := Inspect(root, repo, s.ID(), 0)
	requireOK(t, err)
	if len(detail.History) != 1 || detail.History[0].Execution == nil || len(detail.History[0].Execution.Steps) != 1 {
		t.Fatalf("missing recovered step: %+v", detail.History)
	}
	step := detail.History[0].Execution.Steps[0]
	if step.Results[0].ResultMetadata == nil || !reflect.DeepEqual(step.Results[0].Feedback, []string{"read after both"}) {
		t.Fatalf("inspection lost feedback: %+v", step)
	}
}

// fx decoded a gx checkpoint and re-encoded these two tool results and comments.
func TestApprovalFeedbackPortableCheckpoint(t *testing.T) {
	data, err := os.ReadFile("testdata/engine-v2-approval-feedback.fxcp")
	requireOK(t, err)
	for range 2 {
		restored := NewEphemeral(t.TempDir())
		requireOK(t, restored.RestoreEngineCheckpoint(data))
		msgs := restored.Messages()
		if len(msgs) != 7 || msgs[3].ToolCallID != "bb" || !msgs[3].ToolFailed || msgs[4].ApprovalFeedbackFor != "aa" || msgs[5].ApprovalFeedbackFor != "bb" || msgs[4].Content != "allow comment" || msgs[5].Content != "deny comment" {
			t.Fatalf("restored batch: %+v", msgs)
		}
		data, err = restored.EngineCheckpoint()
		requireOK(t, err)
	}
}

func TestScopedRulesAtInterruptedBatchBoundary(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	s := newSession(t, root, repo)
	requireOK(t, s.BeginTurn(model.Message{Role: "user", Content: "inspect"}, "system", true))
	calls := []model.Call{{ID: "one", Name: "shell", Arguments: "{}"}, {ID: "two", Name: "read_file", Arguments: "{}"}}
	requireOK(t, s.Append(model.Message{Role: "assistant", Calls: calls}))
	source := model.NoteSource{Path: filepath.Join(repo, "sub", "AGENTS.md"), Stamp: 37}
	note := model.BoundaryNote{Text: "scoped rule", Sources: []model.NoteSource{source}}
	requireOK(t, s.DeferForInstructions(calls[0], []model.BoundaryNote{note}))
	if last := s.Messages()[2]; len(last.BoundaryNotes) != 0 {
		t.Fatal(last)
	}
	requireOK(t, s.Close())
	restored, err := OpenID(root, repo, s.ID())
	requireOK(t, err)
	defer restored.Close()
	last := restored.Messages()[3]
	if last.ToolCallID != "two" || !reflect.DeepEqual(last.BoundaryNotes, []model.BoundaryNote{note}) {
		t.Fatal(last)
	}
	requireOK(t, restored.Append(model.Message{Role: "assistant", Content: "done"}))
	portable, err := restored.EngineCheckpoint()
	requireOK(t, err)
	continued := NewEphemeral(repo)
	requireOK(t, continued.RestoreEngineCheckpoint(portable))
	if op := continued.Operations()[0]; op.Status != "deferred" || op.Result != DeferredForInstructions {
		t.Fatal(op)
	}
	prior, current := continued.ScopedRuleStamps()
	if len(prior) != 0 || current[source.Path] != source.Stamp {
		t.Fatal(prior, current)
	}
	requireOK(t, continued.BeginTurn(model.Message{Role: "user", Content: "continue"}, "system", false))
	prior, current = continued.ScopedRuleStamps()
	if prior[source.Path] != source.Stamp || len(current) != 0 {
		t.Fatal(prior, current)
	}
}

func TestCutoffsPreserveCrashBudgetAcrossClaims(t *testing.T) {
	s := newSession(t, t.TempDir(), t.TempDir())
	requireOK(t, s.BeginTurn(model.Message{Role: "user", Content: "work"}, "system", false))
	for _, step := range []struct {
		cutoff  bool
		crashes uint8
	}{
		{true, 0}, {false, 1}, {true, 1}, {false, 2}, {true, 2},
	} {
		_, stopped, err := s.ClaimPendingTurn(PendingTurnClaim{Editor: true, AfterCutoff: step.cutoff})
		requireOK(t, err)
		if stopped || s.JournalCrashes() != step.crashes {
			t.Fatalf("cutoff=%v: stopped=%v, crashes=%d, want %d", step.cutoff, stopped, s.JournalCrashes(), step.crashes)
		}
	}
	_, stopped, err := s.ClaimPendingTurn(PendingTurnClaim{Editor: true})
	requireOK(t, err)
	if !stopped {
		t.Fatal("third unexpected interruption should stop the turn")
	}
}

func TestCancelledTurnContextAfterReopen(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	s := newSession(t, root, repo)
	requireOK(t, s.BeginTurn(model.Message{Role: "user", Content: "start"}, "", true))
	requireOK(t, s.InterruptTurn("partial", &model.TurnSummary{}))
	requireOK(t, s.Close())
	resumed, err := OpenID(root, repo, s.ID())
	requireOK(t, err)
	defer resumed.Close()
	requireOK(t, resumed.BeginTurn(model.Message{Role: "user", Content: "next"}, "", true))
	for _, history := range [][]model.Message{resumed.ContextMessages(), resumed.VisionContextMessages()} {
		if len(history) != 4 || history[1].Role != "assistant" || history[1].Content != "partial\n\nThe previous response ended before completion." || history[2].Role != "user" || history[2].Content != fxAbortedTurnContext || history[3].Content != "next" {
			t.Fatalf("unexpected cancellation context: %+v", history)
		}
	}
	if saved := resumed.Messages(); len(saved) != 2 || saved[0].ImportedInterruption || saved[0].InterruptedReply != "partial" {
		t.Fatalf("projection altered saved messages: %+v", saved)
	}
}

func TestCancelledToolContext(t *testing.T) {
	for _, status := range []string{"cancelled", "completed", "error"} {
		t.Run(status, func(t *testing.T) {
			s := NewEphemeral(t.TempDir())
			requireOK(t, s.BeginTurn(model.Message{Role: "user", Content: "check"}, "", false))
			for i, call := range []model.Call{{ID: "one", Name: "read_file", Arguments: "{}"}, {ID: "two", Name: "shell", Arguments: "{}"}} {
				requireOK(t, s.Append(model.Message{Role: "assistant", Calls: []model.Call{call}}))
				requireOK(t, s.Start(call, "approved"))
				if i == 0 {
					requireOK(t, s.Finish(call.ID, "completed", "file", nil))
				} else {
					requireOK(t, s.Finish(call.ID, status, "command result", nil))
				}
			}
			requireOK(t, s.InterruptTurn("", &model.TurnSummary{}))
			h := s.ContextMessages()
			if len(h) < 6 || h[len(h)-1].Content != fxAbortedTurnContext {
				t.Fatalf("missing boundary: %+v", h)
			}
			if status == "cancelled" {
				if len(h) != 6 || h[3].Content != "Interrupted by user after completing 1 tool call: read_file." || h[4].Content != "aborted by user" || !h[4].ToolFailed {
					t.Fatalf("cancelled command counted as completed: %+v", h[3:])
				}
			} else if len(h) != 7 || h[4].Content != "command result" || h[5].Content != "Interrupted by user after completing 2 tool calls: read_file, shell." {
				t.Fatalf("lost settled command: %+v", h[3:])
			}
			if s.Messages()[4].Content != "command result" {
				t.Fatal("lost original result")
			}
		})
	}
}

func TestCancelledToolOutputHandle(t *testing.T) {
	handle := replayPrefix + strings.Repeat("a", 32) + ".bin"
	record := ToolResultRecord{Text: fmt.Sprintf(`{"full_output_handle":%q}`, handle), CommandResult: &model.CommandResult{OutputFile: &handle}}
	if got := record.cancelledOutput("aborted by user"); got != cancelledCommandReceipt(handle) {
		t.Fatalf("lost replay receipt: %q", got)
	}
	record.Text = `{"full_output_handle":"different"}`
	if got := record.cancelledOutput("aborted by user"); got != "aborted by user" {
		t.Fatalf("used mismatched handle: %q", got)
	}
}
