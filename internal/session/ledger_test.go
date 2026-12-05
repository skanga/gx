package session

import (
	"strings"
	"testing"

	"gx/internal/model"
)

func TestLedgerIDsAndReplacementAcrossFolds(t *testing.T) {
	prior := []Checkpoint{{Entries: []ledgerEntry{
		{ID: "D1", Text: " (M1): first decision."}, {ID: "S1", Text: " (M1): tests pending."}, {ID: "O1", Text: " (M1): confirm the result."},
	}}}
	summary, items := splitLedger("Updated build.\n**Decisions:**\n- D1 (M1): first decision.\n- D1 (M2): second decision.\n  Tests now pass.\n- D2 (M2): keep the fix.\nStatus: S3 (M2): done; replaces S1 and O1.\nFacts:\nF999999 (M2): reported a result.")
	entries := numberEntries(prior, items)
	if summary != "Updated build." || len(entries) != 4 {
		t.Fatalf("%q, %+v", summary, entries)
	}
	for i, want := range []string{"D3", "D2", "S3", "F1"} {
		if entries[i].ID != want {
			t.Fatalf("%+v", entries)
		}
	}
	if !strings.Contains(entries[0].Text, "Tests now pass.") {
		t.Fatal(entries[0])
	}
	prior = append(prior, Checkpoint{Folded: true, Entries: entries}, Checkpoint{Folded: true})
	live := visibleEntries(prior)
	if len(live) != 1 || live[0].ID != "S3" {
		t.Fatalf("surviving entries: %+v", live)
	}
	highest, _ := entryHistory(prior)
	if highest['D'] != 3 || highest['F'] != 1 || highest['O'] != 1 {
		t.Fatal(highest)
	}
}

func TestLedgerSourceDiagnostics(t *testing.T) {
	state := snapshot{Messages: []model.Message{{Role: "user", Content: "Keep it\nsmall."}}}
	_, entries := splitLedger("Rules:\nR1 (M1): “keep it small,”\nR2 (M1): “Always deploy”\nStatus:\nS1 (T8): complete; replaces O7\nOpen:\nO1: where next?")
	checkLedgerEntries(state, 1, entries, compactionSources(state, 0, 1))
	for i, want := range []string{"", "not the user's exact words", "unknown source T8; replaces O7, which does not exist", "no source"} {
		if entries[i].Check != want {
			t.Fatalf("%+v", entries[i])
		}
	}
}
