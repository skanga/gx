package profile

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestResumeGroupMembership(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "hosts")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	for name, record := range map[string]string{
		"original": `{"version":1,"updated_ms":1,"sessions":["b","a","c","c"],"profiles":["main","main","writer","writer"]}`,
		"later":    `{"version":1,"updated_ms":2,"sessions":["a","d"]}`,
		"broken":   `{"version":1,"updated_ms":3,"sessions":["b","invalid/path"]}`,
	} {
		if err := os.WriteFile(filepath.Join(dir, name+".json"), []byte(record), 0600); err != nil {
			t.Fatal(err)
		}
	}
	group, members, err := RestoreHostGroup(root, "b")
	if err != nil || group.id != "original" || !slices.Equal(members, []HostMember{{"c", "writer"}}) {
		t.Fatalf("restore b: %v %v %v", group, members, err)
	}
	group, members, err = RestoreHostGroup(root, "a")
	if err != nil || group.id != "later" || !slices.Equal(members, []HostMember{{"d", ""}}) {
		t.Fatalf("restore a: %v %v %v", group, members, err)
	}
}

func TestLoneProfileGroup(t *testing.T) {
	root := t.TempDir()
	var group HostGroup
	if err := group.Save(root, []HostMember{{"a", "writer"}}); err != nil {
		t.Fatal(err)
	}
	restore, others, err := RestoreHostGroup(root, "a")
	if err != nil || group.id == "" || restore.id != group.id || len(others) != 0 {
		t.Fatalf("restore singleton: %v %v %v", restore, others, err)
	}
	if err := restore.Save(root, []HostMember{{"a", "main"}}); err != nil {
		t.Fatal(err)
	}
	entries, err := os.ReadDir(filepath.Join(root, "hosts"))
	if err != nil || len(entries) != 0 {
		t.Fatalf("removed group: %v %v", entries, err)
	}
}
