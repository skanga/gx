package gateway

import (
	"cmp"
	"slices"
	"strings"
)

var featuredFamilies = []string{"anthropic/claude-fable", "openai/gpt", "xai/grok-build", "anthropic/claude-opus", "zai/glm", "deepseek/deepseek", "minimax/minimax"}

func pickerFamily(id string) string {
	switch {
	case strings.HasPrefix(id, "openai/gpt-") && strings.Contains(strings.ToLower(id), "-codex"):
		return "openai/gpt-codex"
	case strings.HasPrefix(id, "deepseek/deepseek-"):
		return "deepseek/deepseek"
	case strings.HasPrefix(id, "minimax/minimax-"):
		return "minimax/minimax"
	}
	if slash := strings.IndexByte(id, '/'); slash >= 0 {
		for i := slash + 1; i+1 < len(id); i++ {
			if id[i] == '-' && id[i+1] >= '0' && id[i+1] <= '9' {
				return id[:i]
			}
		}
	}
	return id
}

func pickerEligible(m CatalogEntry) bool {
	id := strings.ToLower(m.ID)
	if m.FastVariantOf != "" || strings.Contains(id, "claude-sonnet") || strings.HasPrefix(m.ID, "zai/glm-") && strings.HasSuffix(m.ID, "-fast") {
		return false
	}
	for _, word := range catalogWords(id) {
		switch word {
		case "mini", "nano", "oss", "safeguard":
			return false
		}
	}
	return true
}

func newestFirst(a, b CatalogEntry) int {
	return cmp.Or(cmp.Compare(b.released, a.released), cmp.Compare(len(a.ID), len(b.ID)), strings.Compare(a.ID, b.ID))
}

func deepseekRank(id string) int {
	lower := strings.ToLower(id)
	switch {
	case strings.HasSuffix(id, "-pro"):
		return 0
	case strings.Contains(lower, "-thinking") || strings.Contains(lower, "-reasoning"):
		return 1
	case strings.Contains(lower, "-flash"):
		return 3
	default:
		return 2
	}
}

// PickerEntries puts Gateway's featured models first and retains every distinct ID.
func (c Catalog) PickerEntries() []CatalogEntry {
	featured := make(map[string]CatalogEntry)
	groups := make(map[string][]CatalogEntry)
	var providers []string
	for _, m := range c.Entries {
		if !pickerEligible(m) {
			continue
		}
		provider, _, _ := strings.Cut(m.ID, "/")
		if _, exists := groups[provider]; !exists {
			providers = append(providers, provider)
		}
		groups[provider] = append(groups[provider], m)
		family := pickerFamily(m.ID)
		if !slices.Contains(featuredFamilies, family) {
			continue
		}
		old, exists := featured[family]
		order := newestFirst(m, old)
		if family == "deepseek/deepseek" && old.released == m.released {
			order = cmp.Or(cmp.Compare(deepseekRank(m.ID), deepseekRank(old.ID)), order)
		}
		if !exists || order < 0 {
			featured[family] = m
		}
	}
	seen := make(map[string]bool)
	counts := make(map[string]int)
	out := make([]CatalogEntry, 0, len(c.Entries))
	add := func(m CatalogEntry) {
		if seen[m.ID] {
			return
		}
		seen[m.ID] = true
		provider, _, _ := strings.Cut(m.ID, "/")
		counts[provider]++
		out = append(out, m)
	}
	for _, family := range featuredFamilies {
		if m, ok := featured[family]; ok {
			add(m)
		}
	}
	slices.Sort(providers)
	for _, provider := range providers {
		group := groups[provider]
		limit := 2
		switch provider {
		case "openai", "anthropic":
			limit = 3
		case "google":
			limit = len(geminiLineup)
			for _, id := range geminiLineup {
				for _, m := range group {
					if m.ID == "google/"+id {
						add(m)
						break
					}
				}
			}
		}
		slices.SortStableFunc(group, newestFirst)
		familyCounts := make(map[string]int)
		for _, m := range group {
			if counts[provider] >= limit {
				break
			}
			if provider == "anthropic" || provider == "openai" {
				family := pickerFamily(m.ID)
				familyCounts[family]++
				switch family {
				case "openai/gpt":
					if familyCounts[family] > 2 {
						continue
					}
				case "openai/gpt-codex":
					if familyCounts[family] > 1 {
						continue
					}
				case "anthropic/claude-opus":
					if familyCounts[family] > 3 {
						continue
					}
				default:
					continue
				}
			}
			add(m)
		}
	}
	for _, m := range c.Entries {
		add(m)
	}
	return out
}
