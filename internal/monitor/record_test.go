package monitor

import (
	"encoding/json"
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

func TestSaveMonitorRecordBounds(t *testing.T) {
	dir := NewLogDirectory(t.TempDir(), "session")
	entries := make([]Entry, 17)
	for i := range entries {
		entries[i] = Entry{Label: "ci", Command: "watch"}
	}
	long := strings.Repeat("a", 4095) + "é"
	entries[0] = Entry{Label: long, Command: long}
	if err := dir.Save(entries); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir.root, "session.json"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct{ Monitors []Entry }
	if err := json.Unmarshal(data, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Monitors) != 16 {
		t.Fatalf("wrote %d entries, want 16", len(doc.Monitors))
	}
	if doc.Monitors[0] != (Entry{long[:4095], long[:4095]}) {
		t.Fatalf("first label %d bytes, command %d bytes", len(doc.Monitors[0].Label), len(doc.Monitors[0].Command))
	}
	if entries[0].Command != long {
		t.Fatal("saving modified the active command")
	}
}
