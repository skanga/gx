package session

import (
	"fmt"
	"io"
	"os"
	"path/filepath"
	"testing"

	"gx/internal/model"
)

func TestReplayRequiresRecordedHandleAndCleansEphemeralFiles(t *testing.T) {
	s := NewEphemeral(t.TempDir())
	f, err := s.NewShellReplay()
	if err != nil {
		t.Fatal(err)
	}
	path := f.Name()
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	handle := filepath.Base(path)
	if !IsShellReplay(handle) || IsShellReplay("../"+handle) {
		t.Fatal(handle)
	}
	if _, err := s.OpenShellReplay(handle); err == nil {
		t.Fatal("opened unpublished replay")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Dir(path)); !os.IsNotExist(err) {
		t.Fatalf("temporary replay directory: %v", err)
	}
}

func TestForkChildCancelledReplay(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	parent := newSession(t, root, repo)
	requireOK(t, parent.Append(model.Message{Role: "user", Content: "delegate"}))
	child, err := parent.OpenChild("reviewer")
	requireOK(t, err)
	defer child.Close()
	requireOK(t, child.Append(model.Message{Role: "user", Content: "run tests"}))
	call := model.Call{ID: "active", Name: "shell", Arguments: `{"command":"go test"}`}
	requireOK(t, child.Append(model.Message{Role: "assistant", Calls: []model.Call{call}}))
	requireOK(t, child.Start(call, "approved"))
	file, err := child.NewShellReplay()
	requireOK(t, err)
	const body = "CANCELLED-REPLAY-NEEDLE\x00\xff"
	_, err = file.WriteString(body)
	requireOK(t, err)
	requireOK(t, file.Close())
	handle := filepath.Base(file.Name())
	record := ToolResultRecord{Text: fmt.Sprintf(`{"full_output_handle":%q,"state":"stopped"}`, handle), CommandResult: &model.CommandResult{OutputFile: &handle, StderrBytes: int64(len(body))}}
	requireOK(t, child.FinishTool(call.ID, "cancelled", record))
	requireOK(t, child.InterruptTurn("", &model.TurnSummary{}))
	requireOK(t, parent.Append(model.Message{Role: "assistant", Content: "finished"}))
	unpublished, err := child.NewShellReplay()
	requireOK(t, err)
	requireOK(t, unpublished.Close())
	fork, err := ForkID(root, repo, parent.ID())
	requireOK(t, err)
	if !fork.FilesComplete || fork.CopiedAgents != 1 {
		t.Fatal(fork)
	}
	requireOK(t, os.Remove(file.Name()))
	dst, err := OpenID(root, repo, fork.ForkID)
	requireOK(t, err)
	defer dst.Close()
	copied, err := dst.OpenChild("reviewer")
	requireOK(t, err)
	defer copied.Close()
	if _, err := os.Lstat(filepath.Join(copied.replayDir(), filepath.Base(unpublished.Name()))); !os.IsNotExist(err) {
		t.Fatal("copied an unpublished replay", err)
	}
	f, err := copied.OpenShellReplay(handle)
	requireOK(t, err)
	defer f.Close()
	data, err := io.ReadAll(f)
	requireOK(t, err)
	if string(data) != body {
		t.Fatalf("replay %q", data)
	}
	incomplete, err := ForkID(root, repo, parent.ID())
	requireOK(t, err)
	if incomplete.FilesComplete {
		t.Fatal("missing child replay went unreported")
	}
}

func TestSiblingForksShareOnlyIdenticalImportedReplays(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	const name = "gx-replay-0123456789abcdef0123456789abcdef.bin"
	requireOK(t, os.WriteFile(filepath.Join(src, name), []byte("original"), 0600))
	for range 2 {
		ok, err := copyReplayFile(src, dst, name)
		requireOK(t, err)
		if !ok {
			t.Fatal("missing replay")
		}
	}
	requireOK(t, os.WriteFile(filepath.Join(src, name), []byte("conflict"), 0600))
	if ok, err := copyReplayFile(src, dst, name); ok || err != ErrInvalidSessionFormat {
		t.Fatal(ok, err)
	}
	got, err := os.ReadFile(filepath.Join(dst, name))
	requireOK(t, err)
	if string(got) != "original" {
		t.Fatal("overwrote sibling replay")
	}
}
