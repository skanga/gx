package mcp

import (
	"strings"
	"testing"
	"unicode/utf8"
)

func TestSignInHistoryKeepsNewest32(t *testing.T) {
	var history signInHistory
	name := "a" + strings.Repeat("é", 40)
	for i := 0; i < 37; i++ {
		history.record(name, "sign_in_failed", "discovery")
	}
	events, dropped := history.snapshot()
	if len(events) != 32 || dropped != 5 {
		t.Fatalf("retained %d dropped %d", len(events), dropped)
	}
	for i, event := range events {
		if event.Sequence != uint64(i+6) || len(event.Server) > 64 || !utf8.ValidString(event.Server) || event.At.IsZero() || event.At.UnixMilli() != event.AtMS || event.Kind != "sign_in_failed" || event.Reason != "discovery" {
			t.Fatalf("event %d: %+v", i, event)
		}
	}
	events[0].Reason = "changed"
	again, _ := history.snapshot()
	if again[0].Reason != "discovery" {
		t.Fatal("snapshot changed live history")
	}
}
