package hooks

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRotatedLogAndMalformedTail(t *testing.T) {
	root := t.TempDir()
	ev := Event{Name: "Stop", Surface: "interactive", SessionID: "one"}
	reason := strings.Repeat("界", 201)
	recordRun(root, ev, Outcome{Ran: 1, Decision: "deny", Reason: &reason}, false)
	path := filepath.Join(root, "logs", "hooks.jsonl")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString(strings.Repeat("\n", rotateBytes)); err != nil {
		t.Fatal(err)
	}
	f.Close()
	recordRun(root, ev, Outcome{Ran: 1, Decision: "deny", Reason: &reason}, true)
	history, err := ReadLog(root, 2)
	if err != nil || len(history.Entries) != 2 {
		t.Fatal(history, err)
	}
	first, last := history.Entries[0], history.Entries[1]
	if first.Reason == nil || len([]rune(*first.Reason)) != 200 || last.Decision != "cancelled" || last.Reason != nil {
		t.Fatal(history)
	}
	f, err = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = f.WriteString("{}\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	history, err = ReadLog(root, 2)
	if err != nil || history.Skipped != 1 || len(history.Entries) != 1 || history.Entries[0].Decision != "cancelled" {
		t.Fatal(history, err)
	}
}

func TestNoRunsAndChangedHook(t *testing.T) {
	root := t.TempDir()
	ev := Event{Name: "PreToolUse", Surface: "ask", Match: "shell"}
	recordRun(root, ev, Outcome{}, false)
	result, err := ReadLog(root, 20)
	if err != nil || len(result.Entries) != 0 {
		t.Fatal(result, err)
	}
	if _, err := os.Stat(filepath.Join(root, "logs")); !os.IsNotExist(err) {
		t.Fatal(err)
	}
	recordRun(root, ev, Outcome{Decision: "deny", Notices: []Notice{{Kind: "changed", ID: "guard"}}}, false)
	result, err = ReadLog(root, 20)
	if err != nil || len(result.Entries) != 1 || result.Entries[0].Ran != 0 || result.Entries[0].Notices != 1 {
		t.Fatal(result, err)
	}
	data, err := os.ReadFile(result.File)
	if err != nil || !strings.Contains(string(data), `"changed":["guard"]`) {
		t.Fatal(string(data), err)
	}
}
