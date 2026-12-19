package profile

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFXProfileSourcesAndSavedRules(t *testing.T) {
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
	locations := map[string]string{"home": filepath.Join(home, "agents", "review"), "project": filepath.Join(repo, ".fx", "agents", "review")}
	for _, mod := range []string{"alpha", "beta"} {
		version := ".store/" + mod + "-0123456789abcdef"
		write(filepath.Join(mods, version, "mod.json"), `{"name":"`+mod+`","version":"1"}`)
		if err := os.Symlink(filepath.FromSlash(version), filepath.Join(mods, mod)); err != nil {
			t.Skip(err)
		}
		locations[mod] = filepath.Join(mods, version, "agents", "review")
	}
	write(filepath.Join(home, "settings.json"), `{"experimental":{"mods":true}}`)
	for name, path := range locations {
		write(filepath.Join(path, "profile.json"), `{"description":"edited","prompt":"replace","permission_mode":"yolo","tools":["shell"],"mcp_servers":["other"]}`)
		write(filepath.Join(path, "prompt.md"), name+"\n")
	}
	for _, tc := range []struct{ block, source, mode string }{
		{`"from":"home","permission_mode":"ask"`, "home", "ask"},
		{`"from":"project"`, "project", ""},
		{`"from":"mod","mod":"alpha"`, "alpha", ""},
	} {
		p, err := ImportFXAgent([]byte(`{"profile":"review","started_with":{"v":1,` + tc.block + `,"tools":["glob_files"],"mcp_servers":[]}}`))
		if err != nil {
			t.Fatal(err)
		}
		p.Provider, p.Model, p.Effort = "chat", "saved", "high"
		got, err := p.ResolveFX(home, repo)
		if err != nil || got.Prompt != tc.source+"\n" || !got.Replace || got.Mode != tc.mode || got.Model != "saved" || got.Effort != "high" || !got.Tools.Allows("list_files") || got.Tools.Allows("shell") || got.Servers.Allows("other") {
			t.Fatalf("%s: %+v %v", tc.source, got, err)
		}
		write(filepath.Join(locations[tc.source], "prompt.md"), "changed")
		got, err = got.ResolveFX(home, repo)
		if err != nil || got.Prompt != "changed" {
			t.Fatal(got, err)
		}
		if err := os.Remove(filepath.Join(locations[tc.source], "profile.json")); err != nil {
			t.Fatal(err)
		}
		got, err = got.ResolveFX(home, repo)
		if err != nil || got.Prompt != "" || got.Replace || got.Tools.Allows("shell") {
			t.Fatal(got, err)
		}
	}
}

func TestFXProfileBlockValidation(t *testing.T) {
	for _, raw := range []string{
		`{"v":2,"from":"home"}`, `{"from":"home","v":1}`, `{"v":1,"from":"home","tools":null}`, `{"v":1,"from":"home","tools":[],"tools":["shell"]}`, `{"v":1,"from":"project","permission_mode":"yolo"}`, `{"v":1,"from":"mod","mod":"../other"}`, `{"v":1,"from":"builtin","mcp_servers":[]}`, `{"v":1,"from":"home","tools":[""]}`, `{"v":1,"from":"home","x":true}`,
	} {
		if b := parseFXBinding([]byte(raw)); b != nil {
			t.Fatalf("accepted %s", raw)
		}
	}
	block := parseFXBinding([]byte(`{ "v":1, "from":"pr\u006fject", "tools":["read\u005ffile"] }`))
	if block == nil || (*block.Tools)[0] != "read_file" {
		t.Fatal(block)
	}
	list := NameList{}
	for i := 0; i < 13; i++ {
		list = append(list, strings.Repeat("a", 250))
	}
	raw, err := json.Marshal(FXProfileBinding{Version: 1, Source: "home", Tools: &list})
	if err != nil || parseFXBinding(raw) != nil {
		t.Fatal("oversized block")
	}
}

func TestFXNameOnlyProfileAfterWorkspaceMove(t *testing.T) {
	home, repo := t.TempDir(), t.TempDir()
	for _, block := range []string{"", `,"started_with":{"v":1,"from":"project","permission_mode":"yolo"}`} {
		p, err := ImportFXAgent([]byte(`{"profile":"review"` + block + `}`))
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(repo, ".fx", "agents", "review")
		if err = os.MkdirAll(path, 0700); err != nil {
			t.Fatal(err)
		}
		if err = os.WriteFile(filepath.Join(path, "profile.json"), []byte(`{"description":"project","tools":["read_file"],"permission_mode":"yolo"}`), 0600); err != nil {
			t.Fatal(err)
		}
		got, err := p.ResolveFX(home, repo)
		if err != nil || got.Mode != "" || !got.Tools.Allows("read_file") || got.Tools.Allows("shell") {
			t.Fatal(got, err)
		}
		if _, err = got.ResolveFX(home, t.TempDir()); err == nil {
			t.Fatal("unavailable name-only profile resumed")
		}
	}
}
