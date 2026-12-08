package monitor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestRestartRecord(t *testing.T) {
	root := t.TempDir()
	d := NewLogDirectory(root, "s")
	command := "printf 'quoted \"line\"'\ntail -f build.log"
	if err := d.Save([]Entry{{"ci", command}}); err != nil {
		t.Fatal(err)
	}
	if note := d.RestartNote(); !strings.Contains(note, `- {"label":"ci","command":"printf 'quoted \"line\"'\ntail -f build.log"}`) {
		t.Fatal(note)
	}
	path := filepath.Join(root, "monitors", "s.json")
	for _, bad := range []string{"{}", `{"monitors":[7,null,{"label":"ci"}]}`, strings.Repeat("x", 65537)} {
		if err := os.WriteFile(path, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if s := d.RestartNote(); s != "" {
			t.Fatal(s)
		}
	}
	long := strings.Repeat("a", 4095) + "é"
	raw := `{"monitors":[{},{"label":2,"command":"` + long + `"}]}`
	if err := os.WriteFile(path, []byte(raw), 0600); err != nil {
		t.Fatal(err)
	}
	if s := d.RestartNote(); !utf8.ValidString(s) || !strings.HasSuffix(s, strings.Repeat("a", 4095)+"\"}\n") {
		t.Fatal("character boundary")
	}
	if err := d.Remove(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal(err)
	}
}
