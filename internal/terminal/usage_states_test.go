package terminal

import (
	"strings"
	"testing"
	"time"

	"gx/internal/gateway"
)

func TestUsageUnavailableGuidance(t *testing.T) {
	for _, tt := range []struct{ reason, title, hint string }{
		{"no_gateway_sign_in", "not signed in to AI Gateway", "(use /login, or set AI_GATEWAY_API_KEY)"},
		{"no_team", "gx login has no team", "(use /login to pick a team)"},
		{"unsupported_provider", "this provider's usage isn't shown yet", "(use /provider and pick AI Gateway to see AI Gateway usage)"},
		{"refresh_needed", "the sign-in needs a refresh", "(send a message to renew it, then reopen /usage)"},
	} {
		t.Run(tt.reason, func(t *testing.T) {
			p := usagePanel{report: gateway.UsageReport{Status: "unavailable", Reason: &tt.reason}}
			lines, _, _ := p.rows(80, 24)
			if strings.Join(lines, "\n") != "Usage: "+tt.title+"\n\n  "+tt.hint+"\nesc close" {
				t.Fatal(lines)
			}
			p.input(inputEvent{pasted: true, line: "query"})
			lines, row, col := p.rows(80, 24)
			if lines[row] != "┃ query" || col != 7 {
				t.Fatal(lines, row, col)
			}
			if close, refresh := p.input(inputEvent{key: 18}); close || !refresh {
				t.Fatal("Ctrl+R did not request refresh")
			}
		})
	}
}

func TestUsageRefreshStates(t *testing.T) {
	now := time.Now()
	at := now.Add(-2 * time.Minute).UnixMilli()
	reason := "network"
	for _, test := range []struct{ source, service string }{
		{"grok", "Grok"}, {"chatgpt", "ChatGPT"}, {"ai_gateway", "AI Gateway"},
	} {
		t.Run(test.source, func(t *testing.T) {
			p := usagePanel{index: 2, report: gateway.UsageReport{Status: "fetching", Source: test.source}}
			check := func(want ...string) {
				t.Helper()
				lines, _, _ := p.rows(110, 32)
				view := strings.Join(lines, "\n")
				for _, part := range want {
					if !strings.Contains(view, part) {
						t.Fatalf("missing %q in %s", part, view)
					}
				}
			}
			check("fetching…", "fetching usage from "+test.service, "esc close")
			p.report.Status = "failed"
			p.report.Reason = &reason
			check("couldn't reach "+test.service, "(press ctrl+r to retry)")
			p.report.Fetched = &at
			plan := "fixture"
			switch test.source {
			case "chatgpt":
				p.report.Codex = &gateway.CodexUsage{Plan: plan}
			case "grok":
				p.report.Grok = &gateway.GrokUsage{Settings: &gateway.GrokSettings{Plan: &plan}}
			default:
				p.report.Models = []gateway.ModelUsage{{Model: plan}}
			}
			check("couldn't reach "+test.service+", last updated 2m ago", plan)
			p.reply = make(chan gateway.UsageReport)
			check("updating…", plan)
			p.reply = nil
			p.report.Status = "ready"
			p.report.Reason = nil
			check("updated 2m ago", plan)
		})
	}
}

func TestUsageHintWidths(t *testing.T) {
	p := usagePanel{report: gateway.UsageReport{Status: "ready", Source: "ai_gateway", Models: []gateway.ModelUsage{{Model: "test"}}}}
	for _, test := range []struct {
		width int
		hint  string
	}{
		{80, "↑↓ navigate     tab period     enter detail     ctrl+r refresh     esc close"},
		{50, "↑↓ move  tab period  enter detail  ctrl+r  esc"},
		{32, "↑↓  enter  tab  ctrl+r  esc"},
	} {
		lines, _, _ := p.rows(test.width, 24)
		if lines[len(lines)-1] != test.hint {
			t.Fatal(lines)
		}
	}
}
