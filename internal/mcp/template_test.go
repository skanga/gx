package mcp

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestTemplateExpansion(t *testing.T) {
	t.Setenv("GX_VAR", "fixture")
	t.Setenv("GX_EMPTY", "")
	for _, tc := range []struct{ in, want string }{
		{"${GX_VAR}", "fixture"}, {"${GX_VAR:-other}", "fixture"}, {"${GX_EMPTY:-other}", ""},
		{"${GX_TEMPLATE_NOT_PRESENT:-}", ""}, {"a${GX_TEMPLATE_NOT_PRESENT:-foo}b", "afoob"},
		{"$${GX_VAR}", "${GX_VAR}"}, {"$${1X}", "${1X}"}, {"$${GX_VAR}:${GX_VAR}", "${GX_VAR}:fixture"},
	} {
		budget := len(tc.want)
		got, err := expandTemplate(tc.in, "argument", &budget)
		if err != nil || got != tc.want || budget != 0 {
			t.Errorf("%q got %q, %d bytes left: %v", tc.in, got, budget, err)
		}
	}
	for _, bad := range []string{"${", "${}", "${1K}", "${ABC-DEF}"} {
		if _, err := expandTemplate(bad, "argument", nil); err != invalidTemplate {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

func TestInventoryExpansionBudget(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	t.Setenv("GX_TEMPLATE_BLOCK", strings.Repeat("x", 16384))
	first := `{"mcp":{"full":{"command":"` + strings.Repeat("${GX_TEMPLATE_BLOCK}", 64) + `"},"over":{"command":"x"}}}`
	if err := os.WriteFile(filepath.Join(home, "mcp.json"), []byte(first), 0600); err != nil {
		t.Fatal(err)
	}
	servers, notes, err := Inventory(home, repo)
	if err != nil || len(servers) != 1 || len(servers[0].argv[0]) != 1<<20 || len(notes) != 1 || !strings.Contains(notes[0], "environment_expansion_limit_exceeded") {
		t.Fatal(err, notes)
	}
}

func TestMCPTemplateFields(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	t.Setenv("GX_REF", "private")
	config := `{"mcp":{"web":{"type":"http","url":"https://example.org/${GX_REF}","headers":{"X-Key":"${GX_REF}","X-Literal":"$${GX_REF}"}},"local":{"command":"node","args":["${GX_REF}"],"env":{"A":"${GX_REF}"},"cwd":"${GX_REF}"}}}`
	if err := os.WriteFile(filepath.Join(home, "mcp.json"), []byte(config), 0600); err != nil {
		t.Fatal(err)
	}
	servers, notes, err := Inventory(home, repo)
	if err != nil || len(notes) != 0 || len(servers) != 2 {
		t.Fatal(err, notes)
	}
	web, local := servers[0], servers[1]
	if web.endpoint != "https://example.org/${GX_REF}" || web.headers["X-Key"] != "private" || web.headers["X-Literal"] != "${GX_REF}" || local.argv[1] != "private" || local.env["A"] != "private" || local.cwd != "${GX_REF}" || strings.Contains(local.target, "private") {
		t.Fatal("unexpected expansion")
	}
}
