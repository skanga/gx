package terminal

import (
	"slices"
	"testing"
)

func TestModelPickerRanksIDs(t *testing.T) {
	p := &sessionPicker{label: "Model"}
	for _, id := range []string{"test/other-alpha", "test/alphabet", "test/alpha", "alpha", "other/alpha", "a-l-p-h-a", "amber-leopard-phantom"} {
		p.all = append(p.all, pickerItem{id: id})
	}
	p.filter("ALPHA")
	var ids []string
	for _, item := range p.items {
		ids = append(ids, item.id)
	}
	want := []string{"alpha", "test/alpha", "other/alpha", "test/alphabet", "test/other-alpha", "a-l-p-h-a", "amber-leopard-phantom"}
	if !slices.Equal(ids, want) {
		t.Fatalf("got %v; want %v", ids, want)
	}
}
