package model

import (
	"reflect"
	"testing"
)

func TestWithholdOnlyDroppedImages(t *testing.T) {
	kept := Image{ID: 2, Base64: "kept"}
	images := []Image{{ID: 1, DroppedDigest: "first"}, kept, {ID: 3, DroppedDigest: "last"}}
	history := []Message{{Role: "user", Content: "question", Images: images}, {Role: "tool", Content: "result", Images: images}}
	got := WithholdDroppedImages(history)
	if got[0].Content != "[Image #1 is no longer in this session, which keeps only its newest images.]\n[Image #3 is no longer in this session, which keeps only its newest images.]\nquestion" ||
		got[1].Content != "[2 images from this result are no longer in this session, which keeps only its newest images.]\nresult" {
		t.Fatalf("unexpected notices: %+v", got)
	}
	for i, m := range got {
		if !reflect.DeepEqual(m.Images, []Image{kept}) || len(history[i].Images) != 3 {
			t.Fatal("changed retained image or history")
		}
	}
}
