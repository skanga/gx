package session

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/model"
)

func TestForkedImageHandleSurvivesSourceCorruption(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	s, err := Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	call := model.Call{ID: "one", Name: "read_file", Arguments: `{"path":"a.gif"}`}
	for _, msg := range []model.Message{{Role: "user", Content: "inspect"}, {Role: "assistant", Calls: []model.Call{call}}} {
		if err := s.Append(msg); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Start(call, "approved"); err != nil {
		t.Fatal(err)
	}
	img := model.Image{Name: "a.gif", MediaType: "image/gif", Base64: "R0lGODlhAQABAA=="}
	if err := s.FinishRead(call.ID, "completed", "attached", true, &img); err != nil {
		t.Fatal(err)
	}
	if err := s.Append(model.Message{Role: "assistant", Content: "inspected"}); err != nil {
		t.Fatal(err)
	}
	msg := s.Messages()[2]
	if msg.ToolImageHandle == "" || len(msg.Images) != 0 {
		t.Fatal(msg)
	}
	fork, err := ForkID(root, repo, s.ID())
	if err != nil || !fork.FilesComplete {
		t.Fatal(fork, err)
	}
	dst, err := OpenID(root, repo, fork.ForkID)
	if err != nil {
		t.Fatal(err)
	}
	defer dst.Close()
	dir, err := s.imageDir()
	if err != nil {
		t.Fatal(err)
	}
	digest := strings.TrimSuffix(strings.TrimPrefix(msg.ToolImageHandle, imageHandlePrefix), ".txt")
	if err = os.WriteFile(filepath.Join(dir, digest), []byte("damaged"), 0600); err != nil {
		t.Fatal(err)
	}
	if err = s.RecallToolImages(msg.ToolImageHandle); err == nil {
		t.Fatal("loaded corrupted image")
	}
	if got := s.ContextMessages()[2]; !strings.Contains(got.Content, "Stored tool image unavailable") || len(got.Images) != 0 {
		t.Fatal(got)
	}
	if got := dst.ContextMessages()[2]; len(got.Images) != 1 || got.Images[0].Base64 != img.Base64 {
		t.Fatal(got)
	}
	partial, err := ForkID(root, repo, s.ID())
	if err != nil || partial.FilesComplete {
		t.Fatal(partial, err)
	}
	other, err := Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	if err = other.RecallToolImages(msg.ToolImageHandle); err == nil {
		t.Fatal("other conversation accepted handle")
	}
}

func TestToolImagePackRecall(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	s, err := Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	call := model.Call{ID: "media", Name: "mcp_fixture_camera", Arguments: "{}"}
	if err := s.Append(model.Message{Role: "assistant", Calls: []model.Call{call}}); err != nil {
		t.Fatal(err)
	}
	if err := s.Start(call, "approved"); err != nil {
		t.Fatal(err)
	}
	images := []model.Image{{MediaType: "image/gif", Base64: "R0lGODlhAQABAA=="}, {MediaType: "image/png", SourceRef: "host:snapshot"}}
	if err := s.FinishTool(call.ID, "completed", ToolResultRecord{Text: "frames", Images: images}); err != nil {
		t.Fatal(err)
	}
	id := s.ID()
	msgs := s.Messages()
	handle := msgs[len(msgs)-1].ToolImageHandle
	if handle == "" || len(msgs[len(msgs)-1].Images) != 0 {
		t.Fatal("missing image pack")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = OpenID(root, repo, id)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if err := s.RecallToolImages(handle); err != nil {
		t.Fatal(err)
	}
	history := s.ContextMessages()
	got := history[len(history)-1].Images
	if len(got) != 2 || got[0].Base64 != images[0].Base64 || got[1].SourceRef != images[1].SourceRef || got[1].Base64 != "" {
		t.Fatalf("restored %v", got)
	}
}

func TestCheckpointIncludesStoredToolImages(t *testing.T) {
	s, err := Open(t.TempDir(), t.TempDir(), false)
	requireOK(t, err)
	defer s.Close()
	call := model.Call{ID: "camera", Name: "camera", Arguments: "{}"}
	requireOK(t, s.Append(model.Message{Role: "user", Content: "take a photo"}))
	requireOK(t, s.Append(model.Message{Role: "assistant", Calls: []model.Call{call}}))
	requireOK(t, s.Start(call, "approved"))
	images := []model.Image{{MediaType: "image/gif", Base64: "R0lGODlhAQABAA=="}, {MediaType: "image/png", SourceRef: "host:snapshot"}}
	requireOK(t, s.FinishTool(call.ID, "completed", ToolResultRecord{Text: "frames", Images: images}))
	requireOK(t, s.Append(model.Message{Role: "assistant", Content: "done"}))
	if s.Messages()[2].ToolImageHandle == "" {
		t.Fatal("expected a stored image pack")
	}
	data, err := s.EngineCheckpoint()
	requireOK(t, err)
	dst := NewEphemeral(t.TempDir())
	requireOK(t, dst.RestoreEngineCheckpoint(data))
	result := dst.Messages()[2]
	if result.Content != "frames" || result.ToolImageHandle != "" || len(result.Images) != 2 || result.Images[0].Base64 != images[0].Base64 || result.Images[1].SourceRef != images[1].SourceRef {
		t.Fatalf("incomplete portable image result: %+v", result)
	}
}
