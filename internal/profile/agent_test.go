package profile

import (
	"os"
	"path/filepath"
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
	check := func(model string) {
		t.Helper()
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
}
