package session

import (
	"gx/internal/model"
	"testing"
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
