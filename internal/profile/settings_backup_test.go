package profile

import (
	"bytes"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"
)

func TestSettingsBackupRetention(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, SettingsFile)
	original := []byte("{ \"unrelated\": 7 }\n")
	if err := os.WriteFile(path, original, 0600); err != nil {
		t.Fatal(err)
	}
	var previous [][]byte
	for i := range 8 {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		previous = append(previous, data)
		enabled := i%2 == 0
		changed, err := SetJSONBoolSetting(root, MessageBackground, &enabled)
		if !changed || err != nil {
			t.Fatal(changed, err)
		}
		changed, err = SetJSONBoolSetting(root, MessageBackground, &enabled)
		if changed || err != nil {
			t.Fatal(changed, err)
		}
	}
	dir := filepath.Join(root, "backups")
	copies, err := os.ReadDir(dir)
	if err != nil || len(copies) != 5 {
		t.Fatal(copies, err)
	}
	var sequences []int
	for _, e := range copies {
		parts := settingsCopyName.FindStringSubmatch(e.Name())
		if parts == nil {
			t.Fatal(e.Name())
		}
		n, err := strconv.ParseInt(parts[3], 16, 32)
		if err != nil || n < 4 || n > 8 {
			t.Fatal(e.Name(), err)
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil || !bytes.Equal(data, previous[n-1]) {
			t.Fatal(e.Name(), string(data), err)
		}
		sequences = append(sequences, int(n))
	}
	slices.Sort(sequences)
	if !slices.Equal(sequences, []int{4, 5, 6, 7, 8}) {
		t.Fatal(sequences)
	}
}
