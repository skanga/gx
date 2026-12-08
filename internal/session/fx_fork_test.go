package session

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"testing"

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
