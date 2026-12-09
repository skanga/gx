package workspace

import (
	"strings"
	"testing"
)

func TestToolboxInventoryMatchesFX(t *testing.T) {
	// Expected values from fx's toolbox.entriesHash.
	for _, tc := range []struct {
		v    ToolboxInventory
		want uint64
	}{
		{ToolboxInventory{}, 290873116282709081},
		{ToolboxInventory{Tools: []string{"x"}}, 16398823604924892130},
		{ToolboxInventory{Skills: []string{"go"}, Servers: []string{"fixture"}, Tools: []string{"read_file"}}, 17966420533555991816},
		{ToolboxInventory{Skills: []string{"abcdefghijklmnopqrstuvwxyz0123456789"}, Servers: []string{"example"}, Tools: []string{"run"}}, 6905114574478446909},
	} {
		if got := tc.v.Hash(); got != tc.want {
			t.Errorf("hash of %+v = %d, want %d", tc.v, got, tc.want)
		}
	}
	note := ToolboxInventory{Skills: []string{"<one>", strings.Repeat("&", 1024)}, Tools: []string{"run"}}.ChangeNote()
	if !strings.Contains(note, "Skills: &lt;one&gt;, and 1 more: find them with toolbox search\nTools: run\n") || len(note) > 4096 {
		t.Fatalf("change note = %q", note)
	}
}
