package mcp

import (
	"gx/internal/retrieval"
	"testing"
)

func TestCursorBindsSearchableCatalog(t *testing.T) {
	a := retrieval.Document{Key: "mcp_monitor", Primary: []string{"monitor", "incidents"}}
	b := retrieval.Document{Key: "mcp_archive", Secondary: []string{"search logs"}}
	prefix := catalogCursor("monitor", "s", []retrieval.Document{a, b})
	if prefix != catalogCursor("monitor", "s", []retrieval.Document{b, a}) {
		t.Fatal("reordering changed the cursor")
	}
	if prefix == catalogCursor("archive", "s", []retrieval.Document{a, b}) {
		t.Fatal("cursor reused across queries")
	}
	b.Secondary = []string{"updated instructions"}
	if prefix == catalogCursor("monitor", "s", []retrieval.Document{a, b}) {
		t.Fatal("change outside matched tools did not invalidate the cursor")
	}
}
