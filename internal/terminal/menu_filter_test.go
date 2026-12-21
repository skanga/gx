package terminal

import (
	"testing"

	"gx/internal/mcp"
)

func TestSettingsSearchIDsAndValues(t *testing.T) {
	p := settingsPanel{values: map[string]string{"model": "fixture-v2", "effort": "high"}}
	for query, want := range map[string]string{
		"statusline_workspace": "workspace",
		"prompt_history":       "history",
		"ultrafast_mode":       "ultrafast",
		"fixture-v2":           "model",
		"rsn high":             "effort",
	} {
		p.query.set(query)
		rows := p.rows()
		if len(rows) != 1 || rows[0].key != want {
			t.Errorf("query %q got %v want %s", query, rows, want)
		}
	}
	p.category = 1
	p.query.set("fixture-v2")
	if rows := p.rows(); len(rows) != 0 {
		t.Errorf("value escaped Interface filter: %v", rows)
	}
}

func TestMCPMenuSearch(t *testing.T) {
	m := mcpMenu{}
	servers := []mcp.ServerCompletion{{Name: "alpha-beta-catalog"}, {Name: "abc"}}
	m.listFilter.set("abc")
	m.refresh(servers)
	if len(m.servers) != 1 || m.servers[0].Name != "abc" {
		t.Fatal(m.servers)
	}
	m.refresh(servers[:1])
	if len(m.servers) != 1 || m.servers[0].Name != "alpha-beta-catalog" {
		t.Fatal(m.servers)
	}
	m.detail = &mcp.ServerDetails{Server: mcp.Server{Name: "probe", Status: "needs_login", Tools: []mcp.Tool{
		{Name: "read_file", Description: "Read the local workspace"},
		{Name: "read_folder", Description: "List remote folders"},
	}}}
	m.toolFilter.set("rdf local")
	rows := m.entries()
	if len(rows) != 3 || rows[0].verb != "login" || rows[1].verb != "remove" || rows[2].label != "read_file" {
		t.Fatal(rows)
	}
	m.toolFilter.set("lcl")
	if rows := m.entries(); len(rows) != 2 {
		t.Fatal("description matched by subsequence", rows)
	}
}
