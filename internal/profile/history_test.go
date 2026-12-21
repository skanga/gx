package profile

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"gx/internal/jsonwire"
)

func TestPromptHistoryJournal(t *testing.T) {
	root, workspace := t.TempDir(), t.TempDir()
	other := filepath.Join(workspace, "other")
	path := filepath.Join(root, "history.jsonl")
	if rows, err := RecentPrompts(root, workspace); err != nil || len(rows) != 0 {
		t.Fatal(rows, err)
	}
	if entries, err := os.ReadDir(root); err != nil || len(entries) != 0 {
		t.Fatal(entries, err)
	}
	record := func(dir, line string) []byte {
		t.Helper()
		stamp := int64(1234)
		text := jsonwire.DurableText(line)
		b, err := json.Marshal(promptRecord{1, &stamp, dir, &text})
		if err != nil {
			t.Fatal(err)
		}
		return append(b, '\n')
	}
	var seed bytes.Buffer
	seed.Write(record(workspace, "older"))
	long := strings.Repeat("z", 75000)
	seed.Write(record(workspace, long))
	for i := 0; i < 600; i++ {
		seed.Write(record(other, strings.Repeat("x", 2048)))
	}
	seed.WriteString(strings.Repeat("z", historyRecordLimit+1) + "\n")
	seed.WriteString("{broken}\n")
	seed.Write(record(workspace, "binary\xff"))
	seed.WriteString("unfinished")
	if err := os.WriteFile(path, seed.Bytes(), 0600); err != nil {
		t.Fatal(err)
	}
	if rows, err := RecentPrompts(root, workspace); err != nil || !slices.Equal(rows, []string{"older", long, "binary\xff"}) {
		t.Fatal("workspace recall", len(rows), err)
	}
	if err := RememberPrompt(root, workspace, "new"); err != nil {
		t.Fatal(err)
	}
	after, err := os.ReadFile(path)
	if err != nil || len(after) > historySizeLimit || bytes.Contains(after, []byte("unfinished")) || bytes.Contains(after, []byte("broken")) {
		t.Fatal(len(after), err)
	}
	if err := RememberPrompt(root, other, "between"); err != nil {
		t.Fatal(err)
	}
	if err := RememberPrompt(root, workspace, "new"); err != nil {
		t.Fatal(err)
	}
	if rows, err := RecentPrompts(root, workspace); err != nil || !slices.Equal(rows, []string{"binary\xff", "new"}) {
		t.Fatal(rows, err)
	}
}

func TestConcurrentPromptsAndLegacyRecall(t *testing.T) {
	root, workspace := t.TempDir(), t.TempDir()
	legacy := historyPath(root, workspace)
	if err := os.MkdirAll(filepath.Dir(legacy), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(legacy, []byte(`["legacy"]`), 0600); err != nil {
		t.Fatal(err)
	}
	var writers sync.WaitGroup
	for i := range 8 {
		writers.Add(1)
		go func() {
			defer writers.Done()
			if err := RememberPrompt(root, workspace, fmt.Sprintf("turn-%d", i)); err != nil {
				t.Error(err)
			}
		}()
	}
	writers.Wait()
	rows, err := RecentPrompts(root, workspace)
	if err != nil || len(rows) != 9 || rows[0] != "legacy" {
		t.Fatal(rows, err)
	}
	slices.Sort(rows)
	if len(slices.Compact(rows)) != 9 {
		t.Fatal(rows)
	}
}
