package session

import (
	"crypto/sha256"
	"encoding/base64"
	"fmt"
	"testing"

	"gx/internal/model"
)

func TestImageWindowByteBoundaryAcrossToolsAndPrompts(t *testing.T) {
	image := func(data string) model.Image {
		return model.Image{Base64: base64.StdEncoding.EncodeToString([]byte(data))}
	}
	history := []model.Message{
		{Role: "user", Images: []model.Image{image("old")}},
		{Role: "tool", Images: []model.Image{image("tool"), {SourceRef: "external"}}},
		{Role: "user", Images: []model.Image{image("ok")}},
		{Role: "user", Images: []model.Image{image("current")}},
	}
	window := ImageWindow{Images: 10, Bytes: 6}
	changed := window.apply(history, true)
	if len(changed) != 1 || changed[0] != 0 || history[0].Images[0].DroppedDigest == "" {
		t.Fatalf("expected only the oldest image to leave: %+v", history)
	}
	if history[1].Images[0].Base64 == "" || history[1].Images[1].SourceRef != "external" || history[3].Images[0].Base64 == "" {
		t.Fatal(history)
	}
	window.apply(history, false)
	if history[1].Images[0].DroppedDigest == "" || history[2].Images[0].DroppedDigest == "" || history[3].Images[0].DroppedDigest == "" {
		t.Fatal("newest image exceeds the entire budget", history)
	}
}

func TestEvictionSurvivesReopenAndKeepsVerifiedTurns(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	s := newSession(t, root, repo)
	s.SetImageWindow(ImageWindow{Images: 1, Bytes: 100})
	for i := 1; i <= 2; i++ {
		img := model.Image{ID: i, MediaType: "image/jpeg", Base64: "/9j/"}
		requireOK(t, s.BeginTurn(model.Message{Role: "user", Content: "look", Images: []model.Image{img}}, "system", false))
		requireOK(t, s.Append(model.Message{Role: "assistant", Content: "done"}))
	}
	requireOK(t, s.Close())
	reopened, err := OpenID(root, repo, s.ID())
	requireOK(t, err)
	defer reopened.Close()
	reopened.SetImageWindow(DefaultImageWindow())
	m := reopened.Messages()
	if m[0].Images[0].DroppedDigest == "" || m[0].Images[0].Base64 != "" || m[2].Images[0].Base64 == "" {
		t.Fatal(m)
	}
	if n, end := reopened.state.verifiedTurns(); n != 2 || end != len(m) {
		t.Fatalf("verified %d turns and %d messages", n, end)
	}
}

func TestToolImageEvictionWaitsForCommittedPrompt(t *testing.T) {
	s := newSession(t, t.TempDir(), t.TempDir())
	s.SetImageWindow(ImageWindow{Images: 1, Bytes: 1024})
	requireOK(t, s.BeginTurn(model.Message{Role: "user", Content: "take a photo"}, "system", false))
	call := model.Call{ID: "camera", Name: "camera", Arguments: "{}"}
	requireOK(t, s.Append(model.Message{Role: "assistant", Calls: []model.Call{call}}))
	requireOK(t, s.Start(call, "approved"))
	gif := model.Image{MediaType: "image/gif", Base64: "R0lGODlhAQABAA=="}
	requireOK(t, s.FinishTool(call.ID, "completed", ToolResultRecord{Text: "frame", Images: []model.Image{gif}}))
	requireOK(t, s.Append(model.Message{Role: "assistant", Content: "done"}))
	first := s.Messages()[2].ToolImageHandle
	prompt := model.Message{Role: "user", Content: "look again", Images: []model.Image{{ID: 1, MediaType: "image/jpeg", Base64: "/9j/"}}}
	requireOK(t, s.BeginTurn(prompt, "system", false))
	discarded, err := s.DiscardUnansweredTurn(nil)
	requireOK(t, err)
	if !discarded || s.Messages()[2].ToolImageHandle != first {
		t.Fatal("discarded prompt changed the saved tool result")
	}
	requireOK(t, s.BeginTurn(prompt, "system", false))
	requireOK(t, s.Append(model.Message{Role: "assistant", Content: "done again"}))
	data, err := s.EngineCheckpointWithImageRefs(CheckpointMeta{})
	requireOK(t, err)
	dst := NewEphemeral(t.TempDir())
	requireOK(t, dst.RestoreEngineCheckpoint(data))
	m := dst.Messages()
	if m[2].Content != "frame" || len(m[2].Images) != 1 || m[2].Images[0].DroppedDigest == "" || m[4].Images[0].Base64 != "/9j/" {
		t.Fatal("checkpoint lost the retention boundary", m)
	}
}

func TestRestoreReadsOnlyNamedImagesWithinNewWindow(t *testing.T) {
	source := newSession(t, t.TempDir(), t.TempDir())
	var names []string
	var last []byte
	for i := 1; i <= 3; i++ {
		raw := []byte{0xff, 0xd8, 0xff, byte(i)}
		name := fmt.Sprintf("%x", sha256.Sum256(raw))
		img := model.Image{ID: i, StoredDigest: name, MediaType: "image/jpeg", Base64: base64.StdEncoding.EncodeToString(raw)}
		if i == 2 {
			img.StoredDigest = "" // An inline image consumes the same budget.
		}
		names = append(names, name)
		last = raw
		requireOK(t, source.BeginTurn(model.Message{Role: "user", Content: "look", Images: []model.Image{img}}, "system", false))
		requireOK(t, source.Append(model.Message{Role: "assistant", Content: "done"}))
	}
	data, err := source.EngineCheckpointWithImageRefs(CheckpointMeta{})
	requireOK(t, err)
	for _, tc := range []struct {
		bytes      int
		reads      int
		inlineKept bool
	}{{8, 1, true}, {4, 1, false}, {3, 0, false}} {
		dst := NewEphemeral(t.TempDir())
		dst.SetImageWindow(ImageWindow{Images: 3, Bytes: tc.bytes})
		reads := 0
		requireOK(t, dst.RestoreEngineCheckpointWithImages(data, func(name string) ([]byte, error) {
			reads++
			if name != names[2] {
				return nil, fmt.Errorf("image %s no longer exists", name)
			}
			return last, nil
		}))
		msgs := dst.Messages()
		if reads != tc.reads || msgs[0].Images[0].DroppedDigest != names[0] || (msgs[2].Images[0].Base64 != "") != tc.inlineKept ||
			(msgs[4].Images[0].Base64 != "") != (tc.reads == 1) {
			t.Fatalf("window %d: reads %d, messages %+v", tc.bytes, reads, msgs)
		}
	}
}
