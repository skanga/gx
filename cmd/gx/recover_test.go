package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/session"
)

func TestRecoverSessionCLI(t *testing.T) {
	profile, repo, other := t.TempDir(), t.TempDir(), t.TempDir()
	src, err := session.Open(profile, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	id := src.ID()
	add := func(m model.Message) {
		t.Helper()
		if err := src.Append(m); err != nil {
			t.Fatal(err)
		}
	}
	add(model.Message{Role: "user", Content: "First question"})
	call := model.Call{ID: "edit", Name: "edit_file", Arguments: `{"path":"file"}`}
	add(model.Message{Role: "assistant", Calls: []model.Call{call}})
	if err := src.Start(call, "approved"); err != nil {
		t.Fatal(err)
	}
	if err := src.Finish(call.ID, "success", "stored output", &model.Edit{Path: "file", Before: "old", After: "new"}); err != nil {
		t.Fatal(err)
	}
	add(model.Message{Role: "assistant", Content: "First done"})
	add(model.Message{Role: "user", Content: "Second question"})
	if err := src.SaveCheckpoint(0, 4, "Keep the edit", session.CompactionFollowUp{}, ""); err != nil {
		t.Fatal(err)
	}
	add(model.Message{Role: "assistant", Content: "Second done"})
	if _, _, err := src.Rename("My saved work"); err != nil {
		t.Fatal(err)
	}
	if err := src.Close(); err != nil {
		t.Fatal(err)
	}
	paths, _ := filepath.Glob(filepath.Join(profile, "sessions", "*", id+".json"))
	if len(paths) != 1 {
		t.Fatal(paths)
	}
	source := paths[0]
	original, err := os.ReadFile(source)
	if err != nil {
		t.Fatal(err)
	}
	run := func(code int, args ...string) string {
		t.Helper()
		cmd := exec.Command(os.Args[0], append([]string{"-test.run=^TestAskProcess$", "--", "session", "recover"}, args...)...)
		cmd.Dir = other
		cmd.Env = append(os.Environ(), "GX_ASK_CHILD=1", "GX_HOME="+profile, "GX_PROVIDER=unavailable")
		var stdout, stderr bytes.Buffer
		cmd.Stdout = &stdout
		cmd.Stderr = &stderr
		cmd.Run()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code || stderr.Len() != 0 {
			t.Fatalf("%v: %v %s %s", args, cmd.ProcessState, &stdout, &stderr)
		}
		return stdout.String()
	}
	for _, damage := range []string{"none", "legacy", "changed text", "truncated message", "damaged first turn", "altered operation"} {
		data := original
		turns := 1
		switch damage {
		case "none":
			turns = 2
		case "legacy":
			var legacy map[string]json.RawMessage
			if err := json.Unmarshal(data, &legacy); err != nil {
				t.Fatal(err)
			}
			delete(legacy, "TurnSeals")
			data, err = json.Marshal(legacy)
			if err != nil {
				t.Fatal(err)
			}
			turns = 2
		case "changed text":
			data = bytes.ReplaceAll(data, []byte("Second question"), []byte("Second qu3stion"))
		case "truncated message":
			data = data[:bytes.LastIndex(data, []byte("Second question"))+3]
		case "damaged first turn":
			turns = 0
			data = bytes.ReplaceAll(data, []byte("First done"), []byte("F1rst done"))
		case "altered operation":
			turns = 0
			data = bytes.Replace(data, []byte(`"After":"new"`), []byte(`"After":"bad"`), 1)
		}
		if err := os.WriteFile(source, data, 0600); err != nil {
			t.Fatal(err)
		}
		if turns == 0 {
			before, _ := filepath.Glob(filepath.Join(filepath.Dir(source), "*.json"))
			if out := run(1, id, "--json"); !strings.Contains(out, "SessionRecoveryBoundaryInvalid") {
				t.Fatal(damage, out)
			}
			after, _ := filepath.Glob(filepath.Join(filepath.Dir(source), "*.json"))
			if len(before) != len(after) {
				t.Fatal("published an invalid recovery")
			}
		} else {
			var result session.RecoveryResult
			out := run(0, "--id", id, "--json")
			if json.Unmarshal([]byte(out), &result) != nil || result.Turns != turns || result.RecoveredID == id || result.Kind != "session_recovery" || result.Status != "recovered" {
				t.Fatal(damage, out)
			}
			dst, err := session.OpenID(profile, repo, result.RecoveredID)
			if err != nil {
				t.Fatal(err)
			}
			msg := dst.Messages()
			if len(msg) != 2*turns+2 || !strings.Contains(dst.Diff(), "+new") {
				t.Fatal(damage, msg, dst.Diff())
			}
			if text, err := dst.ToolResult(session.ResultHandle("stored output")); text != "stored output" || err != nil {
				t.Fatal(text, err)
			}
			if summary, err := session.LatestSummary(profile, repo); err != nil || summary.Title != "My saved work" {
				t.Fatal(summary, err)
			}
			if err := dst.Append(model.Message{Role: "user", Content: "Continue"}); err != nil {
				t.Fatal(err)
			}
			dst.Close()
		}
		if now, err := os.ReadFile(source); err != nil || !bytes.Equal(now, data) {
			t.Fatal("recovery changed source", err)
		}
	}
	if out := run(2, id, "--tail=1", "--json"); !strings.Contains(out, "InvalidSessionRecoveryArgs") {
		t.Fatal(out)
	}
	if out := run(1, "last", "--json"); !strings.Contains(out, "SessionNotFound") {
		t.Fatal(out)
	}
}
