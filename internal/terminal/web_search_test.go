package terminal

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"gx/internal/model"
)

func TestWebSearchRows(t *testing.T) {
	for _, tc := range []struct{ name, args, status, want string }{
		{"exa_search", `{"query":"zig OR arena AND pools SITE:github.com"}`, "started", "Searching GitHub for zig arena pools"},
		{"exa_search", `{"query":"GitHub zig tls","include_domains":["www.","GitHub.com","www.github.com"]}`, "completed", "Searched GitHub for zig tls"},
		{"web_search", `{"query":"release notes","allowed_domains":["arxiv.org","gitlab.com"]}`, "completed", "Searched arXiv, GitLab for release notes"},
		{"parallel_search", `{"query":"npm install error","include_domains":["github.com"]}`, "completed", "Searched the web for npm install error"},
		{"exa_search", `{"query":"“quoted words” site:ziglang.org"}`, "completed", "Searched ziglang.org for quoted words"},
		{"exa_search", `{"query":"site:github.com"}`, "completed", "Searched GitHub"},
		{"exa_search", `{"query":"github"}`, "completed", "Searched GitHub for github"},
		{"web_search", `{"query":"release notes"}`, "error", "Couldn't search release notes"},
	} {
		c := model.Call{Name: "web_search", Arguments: tc.args}
		if tc.name != c.Name {
			c.HostedName = tc.name
		}
		_, got := webSearchLabel(c, tc.status)
		if got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.args, got, tc.want)
		}
	}
	var g toolGroup
	c := model.Call{Name: "web_search", Arguments: `{"query":"GitHub zig allocator for arena pools"}`}
	g.add(c, "", "completed", "", nil)
	shown := g.text(false)
	render := g.webLayout(shown, nil)
	if got := render(36); got != "● Searched GitHub for zig allocator…\n" {
		t.Fatal(got)
	}
	g.add(model.Call{Name: "web_search", Arguments: `{"query":"github tls"}`}, "", "completed", "", nil)
	if got := g.text(false); got != "● Searched GitHub · 2 queries\n├ zig allocator for arena pools\n└ tls\n" {
		t.Fatal(got)
	}
	if render(200) != shown {
		t.Fatal("later call changed the saved layout")
	}
}

func TestSearchTranscriptOrder(t *testing.T) {
	parts := []json.RawMessage{
		json.RawMessage(`{"type":"text","text":"Before."}`),
		json.RawMessage(`{"type":"reasoning","text":"private"}`),
		json.RawMessage(`{"type":"tool-call","toolName":"exa_search","toolCallId":"s","input":{"query":"github zig tls","include_domains":["github.com"],"num_results":5,"secret":"private"}}`),
		json.RawMessage(`{"type":"tool-result","toolName":"exa_search","toolCallId":"s","output":{"type":"json","value":{"error":{"type":"tool_execution_failed","message":"private"}}}}`),
	}
	for _, withTail := range []bool{false, true} {
		if withTail {
			parts = append(parts, json.RawMessage(`{"type":"text","text":"After."}`))
		}
		messages := []model.Message{{Role: "assistant", Content: "Before.After.", Gateway: &model.GatewayReplay{Parts: parts}}}
		var rows []string
		for _, entry := range transcriptEntries(messages, nil) {
			rows = append(rows, entry.text)
		}
		want := []string{"Before.", "● Couldn't search zig tls", "  query: github zig tls", `  include_domains: ["github.com"]`, "  num_results: 5", "After."}
		if !slices.Equal(rows, want) {
			t.Fatalf("%q", rows)
		}
	}
}

func TestWebSearchCountsIdenticalCalls(t *testing.T) {
	var g toolGroup
	c := model.Call{Name: "web_search", HostedName: "exa_search", Arguments: `{"query":"a\u009b31mred"}`}
	for range 2 {
		g.add(c, "", "completed", "", nil)
	}
	if got := g.text(false); got != "● Searched the web for a\\u{009b}31mred · 2 calls\n" {
		t.Fatal(got)
	}
	c.Arguments = `{"query":"another"}`
	g.add(c, "", "completed", "", nil)
	if got := g.text(false); got != "● Searched the web · 3 queries\n├ a\\u{009b}31mred · 2 calls\n└ another\n" {
		t.Fatal(got)
	}
}

func TestWebSearchGroupReflow(t *testing.T) {
	search := func(query, domain string) model.Call {
		args, _ := json.Marshal(map[string]any{"query": query, "include_domains": []string{domain}})
		return model.Call{Name: "web_search", HostedName: "exa_search", Arguments: string(args)}
	}
	var g toolGroup
	g.add(search("scraper import export shipment records bill of lading", "github.com"), "", "completed", "", nil)
	g.add(search("mca21 company master data client", "pypi.org"), "", "completed", "", nil)
	g.add(search("indian company registry data", ""), "", "completed", "", nil)
	wide, draw := g.layout(false)
	if got := draw(40); got != "● Searched the web · 3 queries\n├ scraper import export… · GitHub\n├ mca21 company master data… · PyPI\n└ indian company registry data\n" {
		t.Fatal(got)
	}
	if draw(120) != wide {
		t.Fatal(draw(120))
	}
	var mixed toolGroup
	mixed.add(fetchCall("https://github.com/docs/README.md"), "", "completed", "", nil)
	mixed.add(search("zig release notes", "github.com"), "", "completed", "", nil)
	wide, draw = mixed.layout(false)
	if wide != "● Read a web page, searched GitHub\n├ Fetched README.md · github.com\n└ Searched zig release notes\n" {
		t.Fatal(wide)
	}
	narrow := draw(30)
	if !strings.HasSuffix(narrow, "└ Searched zig… · GitHub\n") {
		t.Fatal(narrow)
	}
	mixed.add(search("", "gitlab.com"), "", "completed", "", nil)
	if got := mixed.text(false); got != "● Searched the web · 2 queries, read a web page\n├ Fetched README.md · github.com\n├ Searched zig release notes · GitHub\n└ Searched GitLab\n" {
		t.Fatal(got)
	}
	if draw(30) != narrow || draw(120) != wide {
		t.Fatal("later calls changed prior search rows")
	}
}

func TestWebSearchWordBoundaries(t *testing.T) {
	for _, tc := range []struct {
		query string
		width int
		want  string
	}{
		{"zig allocator for arena pools", 40, "zig allocator…"},
		{"zig tls client, server and proxy setup", 40, "zig tls client…"},
		{"zig agents (crawl4ai (python) firecrawl camoufox)", 55, "zig agents…"},
		{"zig agents (crawl4ai (python)) firecrawl camoufox and more tools", 60, "zig agents (crawl4ai (python))…"},
		{"(crawl4ai (python) firecrawl camoufox)", 45, "(crawl4ai (python) fi…"},
		{"zaubacorpscrapercinlookupdirectoryexport", 40, "zaubacorpscraper…"},
	} {
		d := searchDisplay{query: tc.query, site: "the web", status: "completed"}
		if got := d.render(false, false, "", tc.width-2); got != "Searched the web for "+tc.want {
			t.Errorf("%d: %q", tc.width, got)
		}
	}
}
