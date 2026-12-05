package profile

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestSavedPassAnswers(t *testing.T) {
	root := t.TempDir()
	id := func(i int) string { return fmt.Sprintf("%032x", i) }
	for i := 0; i < 16; i++ {
		if err := SaveTokenPass(root, id(i), true); err != nil {
			t.Fatal(err)
		}
	}
	if err := SaveTokenPass(root, id(0), true); err != nil {
		t.Fatal(err)
	}
	if err := SaveTokenPass(root, id(1), false); err != nil {
		t.Fatal(err)
	}
	if err := SaveTokenPass(root, id(16), false); err != nil {
		t.Fatal(err)
	}
	if _, known := TokenPass(root, id(0)); known {
		t.Fatal("oldest entry retained")
	}
	for _, team := range []string{id(1), id(16)} {
		if active, known := TokenPass(root, team); active || !known {
			t.Fatalf("lost no-pass answer for %s", team)
		}
	}
}

func TestPassMemoryRecoversMalformedFileAndSerializesWriters(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "token-pass.json")
	if err := os.WriteFile(path, []byte("{"), 0600); err != nil {
		t.Fatal(err)
	}
	results := make(chan error, 8)
	for i := range 8 {
		go func(i int) { results <- SaveTokenPass(root, fmt.Sprintf("%032x", i), i%2 == 0) }(i)
	}
	for range 8 {
		if err := <-results; err != nil {
			t.Fatal(err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var doc struct{ Teams map[string]string }
	if err := json.Unmarshal(data, &doc); err != nil || len(doc.Teams) != 8 {
		t.Fatal(string(data), err)
	}
	for i := range 8 {
		key := fmt.Sprintf("%032x", i)
		want := "no_pass"
		if i%2 == 0 {
			want = "has_pass"
		}
		if doc.Teams[key] != want {
			t.Fatalf("%s: got %s, want %s", key, doc.Teams[key], want)
		}
	}
}
