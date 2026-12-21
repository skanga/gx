package session

import (
	"fmt"
	"strings"
	"testing"
)

func TestChildCapacitySurvivesResumeAndClose(t *testing.T) {
	store, repo := t.TempDir(), t.TempDir()
	parent, err := Open(store, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	open := func(name string) string {
		t.Helper()
		child, err := parent.OpenChild(name)
		if err != nil {
			t.Fatal(err)
		}
		id := child.ID()
		if err := child.Close(); err != nil {
			t.Fatal(err)
		}
		return id
	}
	first := open("first")
	for i := 1; i < 256; i++ {
		open(fmt.Sprintf("worker-%d", i))
	}
	id := parent.ID()
	if err := parent.Close(); err != nil {
		t.Fatal(err)
	}
	parent, err = OpenID(store, repo, id)
	if err != nil {
		t.Fatal(err)
	}
	defer parent.Close()
	if _, err := parent.OpenChild("extra"); err == nil || !strings.Contains(err.Error(), "256 open subagents") {
		t.Fatalf("capacity refusal: %v", err)
	}
	if parent.HasChild("extra") || open("first") != first {
		t.Fatal("capacity check changed the open conversations")
	}
	if err := parent.ArchiveChild("first"); err != nil {
		t.Fatal(err)
	}
	open("extra")
	if got := len(parent.OpenChildNames()); got != 256 {
		t.Fatalf("open children = %d", got)
	}
}
