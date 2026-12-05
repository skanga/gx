package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRepositoryRoot(t *testing.T) {
	root := t.TempDir()
	sub := filepath.Join(root, "nested", "package")
	if err := os.MkdirAll(sub, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".git"), []byte("gitdir: elsewhere"), 0644); err != nil {
		t.Fatal(err)
	}
	if got := repositoryRoot(sub); got != root {
		t.Fatalf("workspace %q, want %q", got, root)
	}
}
