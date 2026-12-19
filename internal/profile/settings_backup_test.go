package profile

import (
	"bytes"
	"errors"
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

func TestMalformedSettingsCopies(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, SettingsFile)
	value := true
	save := func(data []byte, want error) {
		t.Helper()
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			changed, err := SetJSONBoolSetting(root, SessionTitles, &value)
			if changed || !errors.Is(err, want) {
				t.Fatal(changed, err)
			}
		}
		current, err := os.ReadFile(path)
		if err != nil || !bytes.Equal(current, data) {
			t.Fatal("primary changed", err)
		}
	}
	for _, data := range []string{"", "[", `{"x":[{"a":1,"a":2}]}`, `{"text":"\ud800"}`, "[]", "null", "7"} {
		save([]byte(data), ErrInvalidSettingsFormat)
	}
	save(bytes.Repeat([]byte("x"), maxSettingsBytes+1), ErrSettingsPrimaryTooLarge)
	matches, err := filepath.Glob(filepath.Join(root, "backups", "settings.json.corrupt.*"))
	if err != nil || len(matches) != 3 {
		t.Fatal(matches, err)
	}
	var recovered []string
	for _, p := range matches {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		recovered = append(recovered, string(data))
	}
	slices.Sort(recovered)
	if !slices.Equal(recovered, []string{"7", "[]", "null"}) {
		t.Fatal(recovered)
	}
}

func TestEncodeSettingsKeepsExistingMemberOrder(t *testing.T) {
	original := []byte(`{"z":[{"y":1,"a":2},false],"q":{},"old":0,"b":1}`)
	doc := map[string]any{
		"z": []any{map[string]any{"y": 3, "a": 2}, map[string]any{"k": 1}, false},
		"q": []any{true}, "b": map[string]any{"new": "value"}, "added": 42,
	}
	got, err := encodeSettings(original, doc)
	want := `{"z":[{"y":3,"a":2},{"k":1},false],"q":[true],"b":{"new":"value"},"added":42}`
	if err != nil || string(got) != want {
		t.Fatalf("encoded %s: %v", got, err)
	}
}
