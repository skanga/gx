package mcp

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

func TestSearchPageFitsArgumentsBeforeDroppingRows(t *testing.T) {
	r := new(Runtime)
	args := json.RawMessage(`{"type":"object","description":"` + strings.Repeat("x", 120) + `"}`)
	var matches []Match
	for i := range 8 {
		name := fmt.Sprintf("read%d", i)
		matches = append(matches, Match{Name: "mcp_s_" + name, wireName: name, Server: "s", Arguments: args, fullDescription: "Read this tool's documentation."})
	}
	page, err := r.SearchPage(matches, 8, 0, "cursor:", 1<<16)
	if err != nil {
		t.Fatal(err)
	}
	body, err := encodeSearchPage(page)
	if err != nil {
		t.Fatal(err)
	}
	for _, delta := range []int{0, -1} {
		page, err = r.SearchPage(matches, 8, 0, "cursor:", len(body)+delta)
		if err != nil || page.ContextLimit != nil || len(page.Tools) != 8 || page.Tools[0].OpenForArguments || page.Tools[7].OpenForArguments != (delta < 0) {
			t.Fatalf("boundary delta %d: %+v, %v", delta, page, err)
		}
	}
	// A reduced page keeps a prefix and a cursor that starts after its last tool.
	page, err = r.SearchPage(matches, 8, 0, "cursor:", 1000)
	if err != nil || page.ContextLimit == nil {
		t.Fatalf("expected an omission: %+v, %v", page, err)
	}
	if page.Count < 1 || page.Count >= 8 {
		t.Fatalf("retained %d rows", page.Count)
	}
	for i, m := range page.Tools {
		if i > 0 && page.Tools[i-1].OpenForArguments && !m.OpenForArguments {
			t.Fatal("restored arguments out of order")
		}
	}
	bounded, err := encodeSearchPage(page)
	if err != nil || len(bounded) > 1000 || *page.ContextLimit.Omitted != 8-page.Count || *page.NextCursor != fmt.Sprintf("cursor:%d", page.Count) {
		t.Fatalf("invalid bounded page: %s, %v", bounded, err)
	}
}
