package model

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
)

var effortName = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// ParseEffort accepts provider-defined level names and fx's automatic aliases.
func ParseEffort(raw string) (string, error) {
	for _, alias := range []string{"auto", "default", "adaptive"} {
		if strings.EqualFold(raw, alias) {
			return "auto", nil
		}
	}
	if effortName.MatchString(raw) {
		return raw, nil
	}
	return "", fmt.Errorf("invalid reasoning effort %q", raw)
}

// EffectiveEffort fits a saved preference to the levels declared by a model.
// Exact provider-defined names work even when they have no standard rank.
func EffectiveEffort(listed []string, wish string) string {
	if wish == "" || wish == "auto" {
		return "auto"
	}
	if slices.Contains(listed, wish) {
		return wish
	}
	ladder := []string{"none", "minimal", "low", "medium", "high", "xhigh", "max"}
	target := slices.Index(ladder, wish)
	if target < 0 {
		return "auto"
	}
	// Search down from the target first, then up from the lowest greater level.
	for i := target - 1; i >= 0; i-- {
		if slices.Contains(listed, ladder[i]) {
			return ladder[i]
		}
	}
	for _, level := range ladder[target+1:] {
		if slices.Contains(listed, level) {
			return level
		}
	}
	return "auto"
}
