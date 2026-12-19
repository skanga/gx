package session

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/model"
)

func TestLegacySavedPageIsReadOnlyAndResumesTimestampTies(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	dir, repo, err := location(root, repo)
	if err != nil {
		t.Fatal(err)
	}
	if err = os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	legacy, err := json.Marshal(snapshot{Version: 1, Repository: repo, ActiveAt: 123000000, Messages: []model.Message{{Role: "user", Content: "Legacy title"}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, digit := range []string{"1", "2", "3"} {
		data := legacy
		if digit == "3" {
			data = []byte("{")
		}
		if err = os.WriteFile(filepath.Join(dir, strings.Repeat(digit, 32)+".json"), data, 0600); err != nil {
			t.Fatal(err)
		}
	}
	p, err := SavedPage(root, repo, false, 1, "")
	if err != nil || p.Count != 1 || p.Skipped != 1 || p.Sessions[0].ID != strings.Repeat("2", 32) || p.Sessions[0].Created != 123 {
		t.Fatal(p, err)
	}
	p, err = SavedPage(root, repo, false, 1, p.Cursor)
	if err != nil || p.More || p.Count != 1 || p.Sessions[0].Title != "Legacy title" || p.Sessions[0].ID != strings.Repeat("1", 32) {
		t.Fatal(p, err)
	}
	data, err := os.ReadFile(filepath.Join(dir, p.Sessions[0].ID+".json"))
	if err != nil || string(data) != string(legacy) {
		t.Fatal("listing changed legacy snapshot", err)
	}
}

func TestPickerCancellationBetweenNativeAndLegacyRows(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	s, err := Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.Append(model.Message{Role: "user", Content: "saved prompt"}); err != nil {
		t.Fatal(err)
	}
	if err = s.Close(); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	seen := false
	rows, err := PickerSummaries(ctx, root, repo, func(first []Summary) {
		if len(first) != 1 || first[0].ID != s.ID() {
			t.Fatal(first)
		}
		seen = true
		cancel()
	})
	if !seen || err != context.Canceled || len(rows) != 0 {
		t.Fatalf("published %v, final %v, err %v", seen, rows, err)
	}
}
