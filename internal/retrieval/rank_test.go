package retrieval

import (
	"reflect"
	"testing"
)

func TestRareShortSecondaryEvidence(t *testing.T) {
	docs := make([]Document, 32)
	for i := range docs {
		docs[i] = Document{Key: "generic-helper", Primary: []string{"generic-helper"}, Secondary: []string{"General workflow guidance"}}
	}
	docs[0].Secondary = []string{"AWS deployment guidance"}
	for _, tc := range []struct {
		query string
		count int
		want  []int
	}{
		{"aws deployment", 32, []int{0}}, {"aws deployment", 31, []int{}}, {"aws aws", 32, []int{}},
	} {
		if got := Rank(tc.query, docs[:tc.count], false); !reflect.DeepEqual(got, tc.want) {
			t.Fatalf("%q across %d tools: got %v, want %v", tc.query, tc.count, got, tc.want)
		}
	}
}
