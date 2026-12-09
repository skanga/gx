package terminal

import (
	"testing"

	"gx/internal/provider"
)

func TestModelTokenLimits(t *testing.T) {
	for n, want := range map[uint32]string{
		999: "999", 1024: "1K", 8192: "8K", 32768: "32K", 131072: "128K",
		262144: "256K", 1048576: "1M", 1572864: "1.5M", 128000: "128K",
		131000: "131K", 202800: "203K", 999999: "1M", 1000000: "1M",
		1050000: "1.05M", 2000000: "2M",
	} {
		if got := modelTokenLimit(n); got != want {
			t.Errorf("%d: got %q, want %q", n, got, want)
		}
	}
}

func TestModelPickerCapabilityFacts(t *testing.T) {
	m := provider.CatalogModel{ID: "provider/model-fast", Capabilities: &provider.Capabilities{
		ContextWindow: 1048576, MaxOutputTokens: 131072, Fast: true, Ultrafast: true,
	}}
	for _, tc := range []struct {
		tokenPass bool
		want      modelFactCells
	}{
		{false, modelFactCells{"", "1M context", "128K output", "Fast, Fast mode, Ultrafast mode"}},
		{true, modelFactCells{"Token Pass", "1M context", "128K output", "Fast, Ultrafast mode"}},
	} {
		m.TokenPass = tc.tokenPass
		if got := modelFacts(m); got != tc.want {
			t.Errorf("token pass %t: got %q, want %q", tc.tokenPass, got, tc.want)
		}
	}
}
