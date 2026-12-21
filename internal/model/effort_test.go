package model

import (
	"strings"
	"testing"
)

func TestParseEffort(t *testing.T) {
	for input, want := range map[string]string{"auto": "auto", "DeFaUlT": "auto", "ADAPTIVE": "auto", "provider-next_2.0": "provider-next_2.0", strings.Repeat("a", 64): strings.Repeat("a", 64)} {
		if got, err := ParseEffort(input); err != nil || got != want {
			t.Fatal(input, got, err)
		}
	}
	for _, input := range []string{"", "very high", "e/2", "élan", strings.Repeat("a", 65)} {
		if _, err := ParseEffort(input); err == nil {
			t.Fatal(input)
		}
	}
}

// Cases ported from fx's model_capabilities.effectiveEffortIn tests.
func TestEffectiveEffort(t *testing.T) {
	for _, tc := range []struct{ offered, wish, want string }{
		{"low medium high xhigh", "max", "xhigh"}, {"low medium high xhigh", "high", "high"},
		{"low medium high", "xhigh", "high"}, {"low medium high", "minimal", "low"},
		{"low medium high", "none", "low"}, {"high low", "medium", "low"},
		{"low high", "think-hard", "auto"}, {"fast deep", "high", "auto"},
		{"fast deep", "deep", "deep"}, {"", "high", "auto"}, {"low high", "auto", "auto"},
	} {
		if got := EffectiveEffort(strings.Fields(tc.offered), tc.wish); got != tc.want {
			t.Errorf("%q with %q: got %q, want %q", tc.wish, tc.offered, got, tc.want)
		}
	}
}

func TestGatewayEffortUpdateUsesListedLevels(t *testing.T) {
	for _, tc := range []struct{ listed, anchor, last, asked, want string }{
		{"low medium high", "high", "", "low", "low"},
		{"low medium high", "high", "low", "low", ""},
		{"low medium high", "auto", "", "medium", ""},
		{"low medium high", "auto", "high", "auto", "medium"},
		{"low high", "high", "", "auto", ""},
		{"low high", "low", "", "max", "high"},
		{"low high", "high", "", "unknown-name", ""},
		{"", "high", "", "low", ""},
	} {
		if got := GatewayEffortUpdate(strings.Fields(tc.listed), tc.anchor, tc.last, tc.asked); got != tc.want {
			t.Errorf("%+v: got %q", tc, got)
		}
	}
}
