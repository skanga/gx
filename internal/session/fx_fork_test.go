package session

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"gx/internal/filelock"
)

func TestForkFXJournal(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	const source, worker = "fxForkParent", "fxForkChild"
	write := fxFamilyFixture(t, home, repo)
	write(source, "root", "",
		`"kind":"turn_started","turn":1`,
		`"kind":"item","turn":1,"type":"user","data":{"text":"parent","images":[]}`,
		`"kind":"child_spawned","child":"fxForkChild","work_id":"w","data":{"agent":"worker"}`,
		`"kind":"item","turn":1,"type":"assistant","data":{"text":"parent reply"}`,
		`"kind":"item","turn":1,"type":"turn_end","data":{"files":[]}`,
		`"kind":"turn_committed","turn":1`,
		`"kind":"set","key":"title","value":"After the turn"`,
		`"kind":"turn_started","turn":2`,
		`"kind":"item","turn":2,"type":"user","data":{"text":"later","images":[]}`)
	write(worker, "child", `,"parent":"fxForkParent"`,
		`"kind":"turn_started","turn":1`,
		`"kind":"item","turn":1,"type":"user","data":{"text":"child","images":[]}`,
		`"kind":"item","turn":1,"type":"assistant","data":{"text":"child reply"}`,
		`"kind":"item","turn":1,"type":"turn_end","data":{"files":[]}`,
		`"kind":"turn_committed","turn":1`,
		`"kind":"turn_started","turn":2`,
		`"kind":"item","turn":2,"type":"user","data":{"text":"too late","images":[]}`)
	dir := filepath.Join(home, "sessions", "v2", source)
	orig, err := os.ReadFile(filepath.Join(dir, "log.jsonl"))
	requireOK(t, err)
	lock, err := filelock.Try(filepath.Join(dir, "lock"))
	requireOK(t, err)
	defer lock.Close()
	term := filepath.Join(home, "terminal", source)
	requireOK(t, os.MkdirAll(term, 0700))
	requireOK(t, os.WriteFile(filepath.Join(term, "capture"), []byte("saved"), 0600))
	fork, err := ForkID(home, repo, source)
	requireOK(t, err)
	if fork.Turns != 1 || fork.CopiedAgents != 1 || !fork.FilesComplete || fork.Repository != repo {
		t.Fatal(fork)
	}
	after, err := os.ReadFile(filepath.Join(dir, "log.jsonl"))
	requireOK(t, err)
	if !bytes.Equal(orig, after) {
		t.Fatal("fork modified its source")
	}
	captured, err := os.ReadFile(filepath.Join(home, "terminal", fork.ForkID, "capture"))
	requireOK(t, err)
	if string(captured) != "saved" {
		t.Fatal(string(captured))
	}
	if _, err := ForkID(home, repo, worker); !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	s, err := OpenStoredID(home, repo, fork.ForkID)
	requireOK(t, err)
	if s.state.Title != "After the turn (fork)" || s.state.Children["worker"] == worker {
		t.Fatal(s.state.Title, s.state.Children)
	}
	requireOK(t, s.Close())
	d, err := Inspect(home, repo, fork.ForkID+"/worker", 0)
	requireOK(t, err)
	if len(d.History) != 1 || d.History[0].Assistant == nil || *d.History[0].Assistant != "child reply" {
		t.Fatalf("%+v", d.History)
	}
}

func TestForkCommittedFXInterruption(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	write := fxFamilyFixture(t, root, repo)
	write("interrupted", "root", "",
		`"kind":"turn_started","turn":1`,
		`"kind":"item","turn":1,"type":"user","data":{"text":"work","images":[]}`,
		`"kind":"item","turn":1,"type":"interruption","data":{"partial_text":"paused here","reason":"cancelled","files":[]}`,
		`"kind":"turn_committed","turn":1`)
	beforeFork := time.Now().UnixMilli()
	fork, err := ForkID(root, repo, "interrupted")
	requireOK(t, err)
	for _, id := range []string{"interrupted", fork.ForkID} {
		detail, err := Inspect(root, repo, id, 0)
		requireOK(t, err)
		if id == fork.ForkID && (detail.Created < beforeFork || detail.Created > detail.Updated) {
			t.Fatalf("fork created at %d, updated at %d, command started at %d", detail.Created, detail.Updated, beforeFork)
		}
		if len(detail.History) != 1 {
			t.Fatal(detail)
		}
		turn := detail.History[0]
		if turn.Kind != "interrupted" || turn.User.Text != "work" || turn.Assistant == nil || *turn.Assistant != "paused here" {
			t.Fatal(turn)
		}
	}
}

func TestForkFXTurnWithOnlyChildEvents(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	write := fxFamilyFixture(t, root, repo)
	write("parent", "root", "",
		`"kind":"turn_started","turn":1`,
		`"kind":"child_spawned","child":"worker","work_id":"w","data":{"agent":"helper"}`,
		`"kind":"child_finished","child":"worker","work_id":"w","outcome":"failed"`,
		`"kind":"turn_committed","turn":1`)
	write("worker", "child", `,"parent":"parent"`)
	fork, err := ForkID(root, repo, "parent")
	requireOK(t, err)
	if fork.Turns != 0 || fork.CopiedAgents != 1 {
		t.Fatal(fork)
	}
	fork, err = ForkID(root, repo, fork.ForkID)
	requireOK(t, err)
	if fork.Turns != 0 || fork.CopiedAgents != 1 {
		t.Fatal(fork)
	}
	s, err := OpenStoredID(root, repo, fork.ForkID)
	requireOK(t, err)
	defer s.Close()
	work, err := s.SavedChildWork("helper")
	if err != nil || work.Outcome != "failed" {
		t.Fatal(work, err)
	}
}

// fx registers copied children after the copied turn's final record. A second
// fork must take that child from its current parent, even if the grandparent
// and its original child have since been removed.
func TestForkFXJournalFromFork(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	write := fxFamilyFixture(t, home, repo)
	write("firstFork", "root", `,"forked_from":{"id":"goneRoot","seq":8}`,
		`"kind":"turn_started","turn":1`,
		`"kind":"child_spawned","child":"goneChild","work_id":"w","data":{"agent":"helper"}`,
		`"kind":"item","turn":1,"type":"user","data":{"text":"task","images":[]}`,
		`"kind":"item","turn":1,"type":"assistant","data":{"text":"ok"}`,
		`"kind":"item","turn":1,"type":"turn_end","data":{"files":[]}`,
		`"kind":"turn_committed","turn":1`,
		`"kind":"child_spawned","child":"ownedChild","work_id":"w","data":{"agent":"helper"}`,
		`"kind":"child_finished","child":"ownedChild","work_id":"w","outcome":"cancelled","data":{"report":false}`)
	write("ownedChild", "child", `,"parent":"firstFork","forked_from":{"id":"goneChild","seq":4}`,
		`"kind":"turn_started","turn":1`,
		`"kind":"item","turn":1,"type":"user","data":{"text":"doing work","images":[]}`)
	fork, err := ForkID(home, repo, "firstFork")
	requireOK(t, err)
	if fork.CopiedAgents != 1 {
		t.Fatal(fork)
	}
	requireOK(t, os.RemoveAll(filepath.Join(home, "sessions", "v2")))
	d, err := Inspect(home, repo, fork.ForkID+"/helper", 0)
	requireOK(t, err)
	if len(d.History) != 1 || d.History[0].Kind != "interrupted" || d.History[0].User.Text != "doing work" {
		t.Fatal(d)
	}
}

func TestForkFXInterruptedTurn(t *testing.T) {
	for _, scenario := range []string{"end before commit", "running tool", "failure before prompt", "unknown reason"} {
		t.Run(scenario, func(t *testing.T) {
			home, repo := t.TempDir(), t.TempDir()
			const source = "stoppedFXTurn"
			records := []string{`"kind":"turn_started","turn":1`}
			if scenario != "failure before prompt" {
				records = append(records, `"kind":"item","turn":1,"type":"user","data":{"text":"check","images":[]}`)
			}
			switch scenario {
			case "end before commit":
				records = append(records, `"kind":"item","turn":1,"type":"assistant","data":{"text":"done"}`, `"kind":"item","turn":1,"type":"turn_end","data":{"files":[]}`, `"kind":"turn_interrupted","turn":1,"reason":"cancel"`)
			case "running tool":
				records = append(records, `"kind":"item","turn":1,"type":"assistant_running","data":{"text":"checking"}`, `"kind":"item","turn":1,"type":"tool_running","data":{"call_id":"run1","tool_name":"shell","arguments_json":"{}"}`, `"kind":"turn_interrupted","turn":1,"reason":"crash"`)
			case "failure before prompt":
				records = append(records, `"kind":"turn_interrupted","turn":1,"reason":"failed"`)
			case "unknown reason":
				records = append(records, `"kind":"turn_interrupted","turn":1,"reason":"unknown"`)
			}
			fxFamilyFixture(t, home, repo)(source, "root", "", records...)
			fork, err := ForkID(home, repo, source)
			if scenario == "unknown reason" {
				if !errors.Is(err, ErrInvalidSessionFormat) {
					t.Fatal(err)
				}
				return
			}
			requireOK(t, err)
			if scenario == "running tool" {
				recovered, err := Recover(home, repo, source)
				requireOK(t, err)
				d, err := Inspect(home, repo, recovered.RecoveredID, 0)
				requireOK(t, err)
				if len(d.History) != 1 || d.History[0].Kind != "interrupted" || d.History[0].Execution == nil || len(d.History[0].Execution.Steps) != 1 {
					t.Fatal(d)
				}
			}
			s, err := OpenStoredID(home, repo, fork.ForkID)
			requireOK(t, err)
			if s.HasPendingTurn() {
				t.Fatal("fork reopened a finished request")
			}
			requireOK(t, s.Close())
			d, err := Inspect(home, repo, fork.ForkID, 0)
			requireOK(t, err)
			if scenario == "failure before prompt" {
				if d.Total != 0 {
					t.Fatal(d)
				}
				return
			}
			if len(d.History) != 1 {
				t.Fatal(d)
			}
			turn := d.History[0]
			if scenario == "end before commit" {
				if turn.Kind != "assistant" || turn.Assistant == nil || *turn.Assistant != "done" {
					t.Fatal(turn)
				}
				return
			}
			if turn.Kind != "interrupted" || turn.Execution == nil || len(turn.Execution.Steps) != 1 {
				t.Fatal(turn)
			}
			step := turn.Execution.Steps[0]
			if step.Assistant == nil || *step.Assistant != "checking" || len(step.Results) != 1 || step.Results[0].ID != "run1" || step.Results[0].Output != fxUnfinishedToolResult {
				t.Fatal(step)
			}
		})
	}
}

func TestFXForkLanguageAtTurnBoundary(t *testing.T) {
	for _, reopen := range []bool{false, true} {
		home, repo := t.TempDir(), t.TempDir()
		const id = "fxLanguage01"
		write := fxFamilyFixture(t, home, repo)
		write(id, "root", "",
			`"kind":"turn_started","turn":1`,
			`"kind":"item","turn":1,"type":"user","data":{"text":"hello","images":[]}`,
			`"kind":"item","turn":1,"type":"assistant","data":{"text":"first reply"}`,
			`"kind":"item","turn":1,"type":"turn_end","data":{"files":[]}`,
			`"kind":"turn_committed","turn":1`,
			`"kind":"set","key":"language","value":"ja"`,
			`"kind":"turn_started","turn":2`,
			`"kind":"item","turn":2,"type":"user","data":{"text":"second","images":[]}`,
			`"kind":"turn_interrupted","turn":2,"reason":"cancel"`,
			`"kind":"set","key":"language","value":"ko"`)
		if reopen {
			s, err := OpenWorkspaceID(home, repo, id)
			requireOK(t, err)
			first, _, err := s.ForkBefore(home, 1)
			requireOK(t, err)
			if got := first.state.conversationLanguage(); got != "und" {
				t.Errorf("first fork language %q", got)
			}
			requireOK(t, first.Close())
			requireOK(t, s.Close())
		}
		fork, err := ForkID(home, repo, id)
		requireOK(t, err)
		page, err := SavedPage(home, repo, false, 10, "")
		requireOK(t, err)
		found := false
		for _, item := range page.Sessions {
			if item.ID == fork.ForkID {
				found = true
				if item.Title != "Untitled session" || item.Language != "ja" {
					t.Errorf("reopen=%v unexpected fork catalog entry %+v", reopen, item)
				}
			}
		}
		if !found {
			t.Fatal("fork missing from catalog")
		}
		detail, err := Inspect(home, repo, fork.ForkID, 0)
		requireOK(t, err)
		if detail.Language != "ja" || len(detail.History) != 2 {
			t.Errorf("reopen=%v fork language %q, turns %d", reopen, detail.Language, len(detail.History))
		}
		original, err := Inspect(home, repo, id, 0)
		requireOK(t, err)
		if original.Language != "ko" {
			t.Errorf("source language %q", original.Language)
		}
	}
}

func TestConvertedLanguageAtCopyBoundary(t *testing.T) {
	for _, action := range []string{"fork", "reopen", "recover"} {
		t.Run(action, func(t *testing.T) {
			home, repo := t.TempDir(), t.TempDir()
			const id = "fxConverted1"
			write := fxFamilyFixture(t, home, repo)
			write(id, "root", "",
				`"kind":"turn_started","turn":1`,
				`"kind":"item","turn":1,"type":"user","data":{"text":"hello","images":[]}`,
				`"kind":"item","turn":1,"type":"assistant","data":{"text":"reply"}`,
				`"kind":"item","turn":1,"type":"turn_end","data":{"files":[]}`,
				`"kind":"turn_committed","turn":1`,
				`"kind":"set","key":"language","value":"und-Latn"`,
				`"kind":"set","key":"v1_source","value":{"fingerprint":"fixture"}`,
				`"kind":"set","key":"language","value":"ko"`)
			var copyID string
			if action == "recover" {
				path := filepath.Join(home, "sessions", "v2", id, "log.jsonl")
				f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
				requireOK(t, err)
				_, err = f.WriteString("torn record\n")
				requireOK(t, err)
				requireOK(t, f.Close())
				recovered, err := Recover(home, repo, id)
				requireOK(t, err)
				copyID = recovered.RecoveredID
			} else {
				if action == "reopen" {
					s, err := OpenWorkspaceID(home, repo, id)
					requireOK(t, err)
					requireOK(t, s.Close())
				}
				fork, err := ForkID(home, repo, id)
				requireOK(t, err)
				copyID = fork.ForkID
				original, err := Inspect(home, repo, id, 0)
				requireOK(t, err)
				if original.Language != "ko" {
					t.Errorf("source language %q", original.Language)
				}
			}
			copy, err := Inspect(home, repo, copyID, 0)
			requireOK(t, err)
			if copy.Language != "und-Latn" {
				t.Errorf("copy language %q", copy.Language)
			}
		})
	}
}
