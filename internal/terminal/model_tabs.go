package terminal

import "strings"

var modelProviderTabs = [...]string{"Anthropic", "OpenAI", "xAI", "Z.AI", "Others"}

func modelProviderTab(id string) string {
	prefix, _, ok := strings.Cut(id, "/")
	if ok {
		switch menuFold(prefix) {
		case "anthropic":
			return "Anthropic"
		case "openai":
			return "OpenAI"
		case "xai":
			return "xAI"
		case "zai":
			return "Z.AI"
		}
	}
	return "Others"
}

// A single provider's tab would contain exactly the same models as All.
func (p *sessionPicker) cycleModelProvider(step int) {
	if p.loading || len(p.modelTabs) < 2 {
		return
	}
	p.modelTab = (p.modelTab + step + len(p.modelTabs)) % len(p.modelTabs)
	p.filter(p.query)
}
