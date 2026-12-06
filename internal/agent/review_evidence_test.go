package agent

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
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
	rows, ok := reviewEdit(edit)
	if !ok || rows != "…\n"+strings.Repeat(" same\n", 5)+"-old\n+new\n" {
		t.Fatal(rows, ok)
	}
	size := reviewFieldLimit - len("review[addition]: \n")
	for _, n := range []int{size, size + 1} {
		_, complete := reviewEdit(model.Edit{After: strings.Repeat("x", n)})
		if complete != (n == size) {
			t.Fatal(n, complete)
		}
	}
	if n := reviewFieldSize("a\n\u202ebé"); n != 1+4+8+1+2 {
		t.Fatal(n)
	}
	if _, ok := reviewEdit(model.Edit{After: strings.Repeat("\t", size/4+1)}); ok {
		t.Fatal("escaped controls must count toward the limit")
	}
	if _, ok := reviewEdit(model.Edit{After: strings.Repeat("x\n", 4000)}); ok {
		t.Fatal("review row labels must count toward the limit")
	}
	rows, ok = reviewEdit(model.Edit{Before: strings.Repeat("unchanged\n", 17000) + "old", After: strings.Repeat("unchanged\n", 17000) + "new"})
	if !ok || rows != "…\n"+strings.Repeat(" unchanged\n", 5)+"-old\n+new\n" {
		t.Fatal(rows, ok)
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
		packet, err := reviewProposal("inspect", action, "")
		if n > reviewFieldLimit {
			if !errors.Is(err, permissions.ErrIncompleteReview) {
				t.Fatal(err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Shell                workspace.ShellRun
			TargetOS, Executable string
			Call                 model.Call
		}
		if json.Unmarshal(packet, &got) != nil || len(got.Shell.Command) != n || got.Shell.Timeout != 5*time.Second || got.Call.Arguments != "" || got.TargetOS == "" || got.Executable == "" {
			t.Fatal("incomplete launch proposal")
		}
	}
}
