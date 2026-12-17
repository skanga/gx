package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"

	"gx/internal/model"
	"gx/internal/permissions"
	"gx/internal/workspace"
)

func TestReviewEditsUseBoundedEncodedRows(t *testing.T) {
	prefix := strings.Repeat("same\n", 12)
	edit := model.Edit{Before: prefix + "old\n", After: prefix + "new\n"}
	rows, counts := reviewEdit(context.Background(), edit)
	if counts == nil || rows != "…\n"+strings.Repeat(" same\n", 5)+"-old\n+new\n" {
		t.Fatal(rows, counts)
	}
	size := reviewFieldLimit - len("review[addition]: \n")
	for _, n := range []int{size, size + 1} {
		_, counts := reviewEdit(context.Background(), model.Edit{After: strings.Repeat("x", n)})
		if (counts != nil) != (n == size) {
			t.Fatal(n, counts)
		}
	}
	if n := reviewFieldSize("a\n\u202ebé"); n != 1+4+8+1+2 {
		t.Fatal(n)
	}
	if _, counts := reviewEdit(context.Background(), model.Edit{After: strings.Repeat("\t", size/4+1)}); counts != nil {
		t.Fatal("escaped controls must count toward the limit")
	}
	if _, counts := reviewEdit(context.Background(), model.Edit{After: strings.Repeat("x\n", 4000)}); counts != nil {
		t.Fatal("review row labels must count toward the limit")
	}
	rows, counts = reviewEdit(context.Background(), model.Edit{Before: strings.Repeat("unchanged\n", 17000) + "old", After: strings.Repeat("unchanged\n", 17000) + "new"})
	if counts == nil || rows != "…\n"+strings.Repeat(" unchanged\n", 5)+"-old\n+new\n" {
		t.Fatal(rows, counts)
	}
}

func TestOversizeReviewHoldsAndAllowsSmallerRetry(t *testing.T) {
	a, _ := newTestAgent(t, "auto")
	file := filepath.Join(t.TempDir(), "external")
	if err := os.WriteFile(file, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	write := func(id, value string) model.Call {
		return toolCall(id, "write_file", map[string]string{"path": file, "content": value})
	}
	large := strings.Repeat("x", 65536)
	calls := []model.Call{write("large", large), write("repeated", large), write("smaller", "small")}
	reviews := 0
	a.Provider = scripted(t, calls, func(history []model.Message) (model.Message, error) {
		reviews++
		if strings.Contains(history[len(history)-1].Content, large) {
			t.Fatal("oversized action sent to reviewer")
		}
		current, err := os.ReadFile(file)
		if err != nil || string(current) != "old" {
			t.Fatal(string(current), err)
		}
		return model.Message{Content: `{"allow":true,"reason":"reviewed smaller edit"}`}, nil
	})
	if err := a.Run(context.Background(), "update file"); err != nil {
		t.Fatal(err)
	}
	ops := a.Session.Operations()
	if len(ops) != 3 || reviews != 1 || ops[0].Status != "denied" || ops[1].Result != ops[0].Result || ops[2].Status != "completed" {
		t.Fatal(len(ops), reviews)
	}
	var result struct {
		Error struct {
			Type, Reason, Suggestion string
			Held                     bool
		}
	}
	if json.Unmarshal([]byte(ops[0].Result), &result) != nil || !result.Error.Held || result.Error.Type != "tool_review_held" || result.Error.Reason != "review_evidence_incomplete" || !strings.Contains(result.Error.Suggestion, "reduce the action") {
		t.Fatal(ops[0].Result)
	}
	current, err := os.ReadFile(file)
	if err != nil || string(current) != "small" {
		t.Fatal(string(current), err)
	}
}

func TestReviewCommandLimitUsesDecodedCommandAndKeepsLaunchOptions(t *testing.T) {
	a, _ := newTestAgent(t, "auto")
	for _, n := range []int{reviewFieldLimit, reviewFieldLimit + 1} {
		command := strings.Repeat("x", n)
		if n > reviewFieldLimit {
			command = command[:n-4] + "\t"
		}
		call := model.Call{Name: "shell", Arguments: `{"command":` + strconv.Quote(command) + `,"timeout_ms":5000}`}
		action, err := a.Workspace.Prepare(context.Background(), call)
		if err != nil {
			t.Fatal(err)
		}
		packet, err := reviewProposal(context.Background(), "inspect", action, "")
		if n > reviewFieldLimit {
			if !errors.Is(err, permissions.ErrIncompleteReview) {
				t.Fatal(err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		if packet.Shell == nil || len(packet.Shell.Command) != n || packet.Shell.Timeout != 5*time.Second || packet.Call.Arguments != "" || packet.TargetOS == "" || packet.Executable == "" {
			t.Fatal("incomplete launch proposal")
		}
	}
}

func TestEndedShellInputSkipsReviewAndAllowsPoll(t *testing.T) {
	if runtime.GOOS != "linux" && runtime.GOOS != "darwin" {
		t.Skip("requires a local PTY")
	}
	a, _ := newTestAgent(t, "auto")
	defer a.Workspace.CloseShellJobs()
	a.Workspace.ShellOwner = a.Session.ID()
	ctx := context.Background()
	start, err := a.Workspace.Prepare(ctx, model.Call{ID: "start", Name: "shell", Arguments: `{"command":"read -r name; printf finished","profile":"clean","tty":true,"yield_time_ms":0}`})
	if err != nil {
		t.Fatal(err)
	}
	out, err := start.Execute(ctx)
	var job struct {
		ID string `json:"session_id"`
	}
	if err != nil || json.Unmarshal([]byte(out), &job) != nil || job.ID == "" {
		t.Fatal(out, err)
	}
	finish, err := a.Workspace.Prepare(ctx, model.Call{ID: "finish", Name: "shell", Arguments: fmt.Sprintf(`{"session_id":%q,"chars":"end\n","yield_time_ms":3000}`, job.ID)})
	if err != nil {
		t.Fatal(err)
	}
	if out, err = finish.Execute(ctx); err != nil || !strings.Contains(out, "completed") {
		t.Fatal(out, err)
	}
	a.Provider = scripted(t, []model.Call{
		toolCall("late", "shell", map[string]string{"session_id": job.ID, "chars": "late"}),
		toolCall("poll", "shell", map[string]string{"session_id": job.ID, "action": "interact"}),
	}, nil)
	if err := a.Run(ctx, "Check the command."); err != nil {
		t.Fatal(err)
	}
	ops := a.Session.Operations()
	if len(ops) != 2 || ops[0].Status != "error" || !strings.Contains(ops[0].Result, "Nothing was sent.") || ops[1].Status != "completed" {
		t.Fatal(ops)
	}
}

func TestReviewPushBranchEvidence(t *testing.T) {
	a, _ := newTestAgent(t, "auto")
	root := a.Workspace.Root
	for _, dir := range []string{".git", "child/nested", "child/.git"} {
		if err := os.MkdirAll(filepath.Join(root, dir), 0700); err != nil {
			t.Fatal(err)
		}
	}
	for name, branch := range map[string]string{".git/HEAD": "outer", "child/.git/HEAD": "feature/画面"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("ref: refs/heads/"+branch+"\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ command, want string }{
		{"git push origin feature/画面", "feature/画面"},
		{"git push -u origin 'feature/画面'", "feature/画面"},
		{"git push origin outer", ""},
		{"git push origin HEAD", ""},
		{"git push origin other # feature/画面", ""},
		{"git push origin other && git push origin feature/画面", ""},
	} {
		call := toolCall("push", "shell", map[string]string{"command": tc.command, "cwd": "child/nested"})
		action, err := a.Workspace.Prepare(context.Background(), call)
		if err != nil {
			t.Fatal(err)
		}
		packet, err := reviewProposal(context.Background(), "", action, "")
		if err != nil {
			t.Fatal(err)
		}
		wire, err := json.Marshal(packet)
		if err != nil || packet.ProvenCurrentBranch != tc.want || strings.Contains(string(wire), `"proven_current_branch"`) != (tc.want != "") {
			t.Fatalf("%s: %s %v", tc.command, wire, err)
		}
	}
}

func TestReviewEditCountsOnWire(t *testing.T) {
	for _, tc := range []struct {
		before, after  string
		added, deleted int
	}{
		{"", "a\nb\n", 2, 0},
		{"a\n", "", 0, 1},
		{"same", "same", 0, 0},
		{"a", "a\n", 1, 0},
		{strings.Repeat("same\n", 17000) + "old", strings.Repeat("same\n", 17000) + "new", 1, 1},
	} {
		packet, err := reviewProposal(context.Background(), "", &workspace.Action{Edit: &model.Edit{Before: tc.before, After: tc.after}}, "")
		if err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(packet)
		if err != nil {
			t.Fatal(err)
		}
		var fields map[string]json.RawMessage
		if err = json.Unmarshal(data, &fields); err != nil {
			t.Fatal(err)
		}
		if string(fields["Additions"]) != strconv.Itoa(tc.added) || string(fields["Deletions"]) != strconv.Itoa(tc.deleted) {
			t.Fatalf("want +%d -%d, got %s", tc.added, tc.deleted, data)
		}
	}
}
