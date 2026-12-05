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
