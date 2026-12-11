package provider

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// ResolveChildModel uses a catalog only for providers that treat it as authoritative.
func (c *Client) ResolveChildModel(ctx context.Context, query string) (id, code, detail string) {
	if c.Connection != nil || (c.Protocol != "codex" && c.Protocol != "gateway") {
		return query, "", ""
	}
	catalog := c.currentCatalog()
	if catalog == nil {
		lookup, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		if _, err := c.Models(lookup); err != nil {
			return query, "", ""
		}
		catalog = c.currentCatalog()
	}
	if catalog == nil || len(catalog.ids) == 0 {
		return query, "", ""
	}
	return matchChildModel(catalog.ids, query)
}

func matchChildModel(ids []string, query string) (id, code, detail string) {
	best := 0
	folded := foldModelID(query)
	var matches []string
	for _, candidate := range ids {
		candidateID := foldModelID(candidate)
		if candidateID == folded {
			return candidate, "", ""
		}
		score := childModelScore(candidate, candidateID, query, folded)
		if score == 0 || score < best {
			continue
		}
		if score > best {
			best = score
			matches = matches[:0]
		}
		if len(matches) < 4 {
			matches = append(matches, candidate)
		}
	}
	// Verbatim matches outrank every suggestion.
	if best >= 1000 {
		if len(matches) == 1 {
			return matches[0], "", ""
		}
		return "", "ambiguous_model", fmt.Sprintf("model override '%s' matches multiple catalog models: %s. Retry with an exact catalog model ID from `gx models ls --json`.", query, strings.Join(matches, ", "))
	}
	message := fmt.Sprintf("unknown model override '%s'", query)
	if len(matches) > 0 {
		message += ". Closest catalog matches: " + strings.Join(matches, ", ") + "."
	} else {
		message += "; no catalog model names match it."
	}
	return "", "unknown_model", message + " Run `gx models ls --json` to list the exact IDs, or omit model to inherit the parent's model."
}

func foldModelID(id string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'A' && r <= 'Z' {
			return r + 'a' - 'A'
		}
		return r
	}, id)
}

func childModelScore(candidate, id, query, folded string) int {
	if strings.Contains(id, folded) {
		if strings.HasPrefix(candidate, query) || strings.HasSuffix(id, "/"+folded) {
			return 1020
		}
		return 1000
	}
	tokens := strings.FieldsFunc(folded, func(r rune) bool { return r == ' ' || r == '-' || r == '/' || r == '_' })
	tokens = tokens[:min(len(tokens), 16)]
	present := 0
	for _, token := range tokens {
		if strings.Contains(id, token) {
			present++
		}
	}
	if len(tokens) > 1 && present == len(tokens) {
		return 80 + 5*present
	}
	i := 0
	for j := 0; j < len(id); j++ {
		if id[j] == folded[i] {
			i++
			if i == len(folded) {
				return 40 + min(i, 20)
			}
		}
	}
	if present > 0 {
		return 20
	}
	return 0
}
