package terminal

import (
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
	render := g.webSearchLayout(shown, nil)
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
