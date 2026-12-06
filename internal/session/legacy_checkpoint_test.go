package session

import (
	"os"
	"strings"
	"testing"
)

func TestLegacyCheckpointText(t *testing.T) {
	data, err := os.ReadFile("testdata/legacy-checkpoint.json")
	requireOK(t, err)
	want, err := os.ReadFile("testdata/legacy-checkpoint.txt")
	requireOK(t, err)
	s := CompactedSummary{Summary: "fx-compactor-v1\n" + string(data)}
	if got := s.Text(); got != string(want) {
		t.Fatalf("rendered checkpoint:\n%s\nwant:\n%s", got, want)
	}
	for _, raw := range []string{"older summary", "fx-compactor-v1\n{", "fx-compactor-v1\nnull", "fx-compactor-v1\n{\"turn_count\":1073741825}"} {
		if got := (CompactedSummary{Summary: raw}).Text(); got != strings.TrimPrefix(raw, "fx-compactor-v1\n") {
			t.Fatalf("fallback %q for input %q", got, raw)
		}
	}
}
