package workspace

import (
	"encoding/json"
	"strings"
	"testing"

	"gx/internal/model"
)

func TestToolboxSearchBudgetAndScope(t *testing.T) {
	w := &Workspace{Root: t.TempDir(), MaxToolResultBytes: 250}
	skills := []Skill{{Name: "review", Description: strings.Repeat("file ", 70), Path: "skills/review/SKILL.md"}}
	q := toolboxSearch{query: "review", skills: skills, limit: 1}
	read := func() (shown, total int) {
		t.Helper()
		body, err := q.output(w)
		if err != nil {
			t.Fatal(err)
		}
		var result struct {
			Counts map[string]int
			Total  map[string]int `json:"total_matches"`
		}
		if err = json.Unmarshal([]byte(body), &result); err != nil {
			t.Fatal(err)
		}
		return result.Counts["skills"], result.Total["skills"]
	}
	if n, total := read(); n != 0 || total != 1 {
		t.Fatal(n, total)
	}
	q.server = "remote"
	if n, total := read(); n != 0 || total != 0 {
		t.Fatal(n, total)
	}
	w.MaxToolResultBytes = 10
	if _, err := q.output(w); err == nil {
		t.Fatal("oversized empty envelope")
	}
	for _, args := range []string{`{"search":"review","limit":21}`, `{"search":"review","cursor":"page"}`, `{"open":"review","search":"file"}`, `{"search":" "}`, `{"open":"review","limit":2}`} {
		if _, err := w.prepareToolbox(model.Call{Name: "toolbox", Arguments: args}, skills); err == nil {
			t.Fatalf("accepted %s", args)
		}
	}
}

func TestWebSearchToolboxPlacement(t *testing.T) {
	w := &Workspace{Root: t.TempDir()}
	if err := w.Placement.Set("web_search=toolbox"); err != nil {
		t.Fatal(err)
	}
	act, err := w.prepareToolbox(model.Call{Name: "toolbox", Arguments: `{"open":"web_search"}`}, nil)
	if err != nil || !strings.Contains(act.definition, "allowed_domains") {
		t.Fatal(act, err)
	}
	call := CarriedTool(model.Call{ID: "s", Name: "toolbox", Arguments: `{"run":"web_search","arguments":{"query":"release notes"}}`})
	if call.ID != "s" || call.Name != "web_search" || call.Arguments != `{"query":"release notes"}` {
		t.Fatal(call)
	}
}
