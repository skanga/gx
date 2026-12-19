package profile

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestProjectAgentFilesAndLimits(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	dir := filepath.Join(repo, ".gx", "agents", "review")
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	settings := filepath.Join(dir, "profile.json")
	write := func(path, text string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []string{`{}`, `{"description":"test","model":"x\r\ny"}`, `{"description":"test","tools":null}`, `{"description":"test","mcp_servers":[""]}`, strings.Repeat(" ", 64<<10+1)} {
		write(settings, bad)
		if _, err := LoadAgent(home, repo, "review"); err == nil {
			t.Fatal("accepted invalid settings")
		}
	}
	write(settings, `{"description":"Only review","permission_mode":"full-access","tools":["*","!glob_files"]}`)
	p, err := LoadAgent(home, repo, "review")
	if err != nil || p.Mode != "" || p.Tools.Allows("list_files") || !p.Tools.Allows("read_file") {
		t.Fatal(p, err)
	}
	prompt := filepath.Join(dir, "prompt.md")
	write(prompt, strings.Repeat("x", 256<<10+1))
	if _, err := LoadAgent(home, repo, "review"); err == nil {
		t.Fatal("accepted oversized prompt")
	}
	if err := os.Remove(prompt); err != nil {
		t.Fatal(err)
	}
	outside := filepath.Join(home, "outside")
	write(outside, "outside")
	if err := os.Symlink(outside, prompt); err != nil {
		t.Skip(err)
	}
	if _, err := LoadAgent(home, repo, "review"); err == nil || !strings.Contains(err.Error(), "outside the repository") {
		t.Fatal(err)
	}
}

func TestAgentModClashAndPrecedence(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	write := func(path, data string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	mods := filepath.Join(home, "mods")
	for _, name := range []string{"beta", "alpha"} {
		version := ".store/" + name + "-0123456789abcdef"
		write(filepath.Join(mods, version, "mod.json"), `{"name":"`+name+`","version":"1"}`)
		write(filepath.Join(mods, version, "agents", "review", "profile.json"), `{"description":"mod","model":"`+name+`","permission_mode":"full-access"}`)
		if err := os.Symlink(filepath.FromSlash(version), filepath.Join(mods, name)); err != nil {
			t.Skip(err)
		}
	}
	write(filepath.Join(repo, ".gx", "agents", "review", "profile.json"), `{"description":"project","model":"local"}`)
	checkListing := func(want string) {
		t.Helper()
		rows, limited := AgentCompletions(home, repo)
		if limited {
			t.Fatal("unexpected scan limit")
		}
		for _, row := range rows {
			if row.Name == "review" {
				if want == "" || row.Model != want {
					t.Fatalf("unexpected completion %+v, want %q", row, want)
				}
				return
			}
		}
		if want != "" {
			t.Fatalf("missing review completion for %q", want)
		}
	}
	check := func(model string) {
		t.Helper()
		checkListing(model)
		p, err := LoadAgent(home, repo, "review")
		if err != nil || p.Model != model || p.Mode != "" {
			t.Fatal(p, err)
		}
	}
	for _, setting := range []string{`{}`, `{"experimental":{"mods":"true"}}`, `{"workspaces":{"here":{"experimental":{"mods":true}}}}`} {
		write(filepath.Join(home, "settings.json"), setting)
		check("local")
	}
	write(filepath.Join(home, "settings.json"), `{"experimental":{"mods":true}}`)
	if _, err := LoadAgent(home, repo, "review"); err == nil || !strings.Contains(err.Error(), "multiple mods (alpha, beta)") {
		t.Fatal(err)
	}
	checkListing("")
	path := filepath.Join(home, "agents", "review", "profile.json")
	write(path, `{"description":"home","model":"home"}`)
	check("home")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	for _, enabled := range []bool{false, false, true, true, false} {
		if err := SetModEnabled(home, "alpha", enabled); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Lstat(filepath.Join(mods, "alpha")); (err == nil) != enabled {
			t.Fatalf("enabled=%v, lstat error=%v", enabled, err)
		}
	}
	if err := SetModEnabled(home, "../alpha", false); err == nil {
		t.Fatal("accepted invalid mod name")
	}
	check("beta")
	if err := os.Symlink(filepath.Join("..", "..", "..", "..", "..", "settings.json"), filepath.Join(mods, ".store", "beta-0123456789abcdef", "agents", "review", "prompt.md")); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadAgent(home, repo, "review"); err == nil {
		t.Fatal("loaded an escaping prompt")
	}
	checkListing("beta") // Suggestions only need the settings file.
}

func TestAgentCompletionLimits(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	dir := filepath.Join(home, "agents")
	if err := os.MkdirAll(filepath.Join(dir, "large"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "large", "profile.json"), make([]byte, (64<<10)+1), 0600); err != nil {
		t.Fatal(err)
	}
	check := func() {
		t.Helper()
		rows, limited := AgentCompletions(home, repo)
		if !limited || len(rows) != 2 || rows[0].Name != "agent" || rows[1].Name != "main" {
			t.Fatalf("limited=%v rows=%v", limited, rows)
		}
	}
	check()
	if err := os.RemoveAll(filepath.Join(dir, "large")); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 129; i++ {
		if err := os.Mkdir(filepath.Join(dir, strconv.Itoa(i)), 0700); err != nil {
			t.Fatal(err)
		}
	}
	check()
}

func TestMissingAgentListsChoices(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	for _, dir := range []string{filepath.Join(home, "agents", "tester"), filepath.Join(repo, ".gx", "agents", "reviewer")} {
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "profile.json"), []byte(`{"description":"test"}`), 0600); err != nil {
			t.Fatal(err)
		}
	}
	_, err := LoadAgent(home, repo, "missing")
	if err == nil || err.Error() != "no profile named 'missing'. Profiles: agent, main, reviewer, tester" {
		t.Fatal(err)
	}
}

func TestProfilePermissionAliases(t *testing.T) {
	for raw, want := range map[string]string{"yolo": "full-access", "Full access": "full-access", "ASK": "ask", "Auto": "auto"} {
		data := []byte(`{"description":"probe","permission_mode":"` + raw + `"}`)
		p, err := parseAgentSettings("probe", data, false, false)
		if err != nil || p.Mode != want {
			t.Errorf("%s: mode %q, error %v", raw, p.Mode, err)
		}
		p, err = parseAgentSettings("probe", data, true, false)
		if err != nil || p.Mode != "" {
			t.Errorf("project %s: mode %q, error %v", raw, p.Mode, err)
		}
	}
}

func TestProfileValidationOrder(t *testing.T) {
	for data, want := range map[string]string{
		`{"description":"a","description":"b"}`:  "profile.json is not valid JSON",
		`[]`:                                     "profile.json must be a JSON object",
		`{"permission_mode":"bad","tools":null}`: "unknown permission_mode 'bad'",
		`{"tools":[""],"permission_mode":"bad"}`: "tools must be a list of names",
		`{"effort":"bad!"}`:                      "unknown effort 'bad!'",
		`{"prompt":"bad"}`:                       "prompt must be 'append' or 'replace'",
	} {
		_, err := parseAgentSettings("probe", []byte(data), false, false)
		if err == nil || err.Error() != "profile 'probe': "+want {
			t.Errorf("%s: got %v, want %s", data, err, want)
		}
	}
}
