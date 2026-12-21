package terminal

import (
	"time"

	"github.com/rivo/uniseg"
	"gx/internal/gateway"
)

func usageHasData(r gateway.UsageReport) bool {
	if r.Status == "unavailable" {
		return false
	}
	switch r.Source {
	case "chatgpt":
		return r.Codex != nil
	case "grok":
		return r.Grok != nil
	}
	return r.Status == "ready" || len(r.Models) > 0 || r.HasRows("today") || r.HasRows("7d") || r.HasRows("month")
}

func usageStatus(r gateway.UsageReport, now time.Time) string {
	if r.Status == "unavailable" {
		return ""
	}
	if r.Status == "fetching" || r.Status == "" {
		if usageHasData(r) {
			return "updating…"
		}
		return "fetching…"
	}
	failure := ""
	if r.Status == "failed" && r.Reason != nil {
		switch r.Source {
		case "chatgpt":
			failure = r.CodexFailure()
		case "grok":
			failure = r.GrokFailure()
		default:
			failure = map[string]string{
				"network":       "couldn't reach AI Gateway",
				"refused":       "AI Gateway refused this sign-in",
				"not_available": "usage reports aren't available for this team",
				"rate_limited":  "rate limited, try again shortly",
				"server":        "AI Gateway error",
				"bad_response":  "unexpected AI Gateway response",
				"cache":         "couldn't save the usage cache",
			}[*r.Reason]
		}
	}
	if r.Fetched != nil {
		age := "updated " + usageAge(now.Sub(time.UnixMilli(*r.Fetched)))
		if failure != "" {
			return failure + ", last " + age
		}
		return age
	}
	if failure != "" {
		return failure
	}
	if r.Status == "ready" {
		return "nothing fetched today"
	}
	return ""
}

func (p *usagePanel) usageMessage(r gateway.UsageReport, width, height int, now time.Time) ([]string, int, int) {
	service, label := "AI Gateway", gateway.SafeLine(r.Label)
	switch r.Source {
	case "chatgpt":
		service, label = "ChatGPT", "codex (ChatGPT)"
	case "grok":
		service, label = "Grok", "grok (xAI)"
	}
	if label == "" {
		label = service
	}
	message := "fetching usage from " + service
	switch r.Status {
	case "unavailable":
		reason := ""
		if r.Reason != nil {
			reason = *r.Reason
		}
		switch reason {
		case "no_gateway_sign_in":
			label, message = "not signed in to AI Gateway", "(use /login, or set AI_GATEWAY_API_KEY)"
		case "no_team":
			label, message = "gx login has no team", "(use /login to pick a team)"
		case "refresh_needed":
			label, message = "the sign-in needs a refresh", "(send a message to renew it, then reopen /usage)"
		default:
			label, message = "this provider's usage isn't shown yet", "(use /provider and pick AI Gateway to see AI Gateway usage)"
		}
	case "failed":
		message = "(press ctrl+r to retry)"
	case "ready":
		message = "no usage yet"
	}
	width = max(1, width-1)
	lines := []string{usageHeading("", label, usageStatus(r, now), width)}
	if height >= 6 {
		lines = append(lines, "")
	}
	if height >= 5 {
		lines = append(lines, "  "+message)
	}
	row, col := 0, 0
	if len(p.query.text) > 0 && height >= 5 {
		text, back := p.query.viewport(max(0, width-2))
		row, col = len(lines), min(width, 2+uniseg.StringWidth(text)-back)
		lines = append(lines, "┃ "+text)
	}
	lines = append(lines, usageHint(width, "esc close", "esc"))
	clipPanelLines(lines, width)
	return lines, row, col
}

func usageHint(width int, variants ...string) string {
	for _, text := range variants {
		if uniseg.StringWidth(text) <= width {
			return text
		}
	}
	return "esc"
}
