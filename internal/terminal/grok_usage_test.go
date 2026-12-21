package terminal

import (
	"strings"
	"testing"
	"time"

	"gx/internal/gateway"
)

// Port of the Grok dashboard fixture in fx's usage_presentation.zig.
func grokPanelFixture(now time.Time) usagePanel {
	used, period, plan := 42.7, "weekly", "SuperGrok Heavy"
	reset := now.Add(76 * time.Hour).UnixMilli()
	at := now.Add(-2 * time.Minute).UnixMilli()
	prepaid, paid, capCents := int64(1250), int64(300), int64(10000)
	return usagePanel{index: 2, report: gateway.UsageReport{Source: "grok", Status: "ready", Fetched: &at, Grok: &gateway.GrokUsage{
		Used: &used, Period: &period, Reset: &reset, Settings: &gateway.GrokSettings{Plan: &plan},
		Products: []gateway.GrokProduct{{Name: "grok build", Used: 61.2}, {Name: "chat", Used: 3}},
		Prepaid:  &prepaid, Paid: &paid, Cap: &capCents,
	}}}
}

func TestGrokUsageDashboard(t *testing.T) {
	now := time.Now()
	p := grokPanelFixture(now)
	for _, width := range []int{31, 47, 48, 81} {
		lines, _, _ := p.grokRows(width, 40, now)
		view := strings.Join(lines, "\n")
		for _, part := range []string{"Usage 2 ", "updated 2m ago", "7d", "42%", "in 3d 4h", "grok build", "61.2%", "chat", "3.0%", "SuperGrok Heavy", "$12.50"} {
			if !strings.Contains(view, part) {
				t.Fatalf("width %d missing %s in %s", width, part, view)
			}
		}
		for _, part := range []string{"pay as you go", "$3.00 of $100.00"} {
			if strings.Contains(view, part) != (width >= 48) {
				t.Fatalf("width %d partial plan column: %s", width, view)
			}
		}
	}
	lines, _, _ := p.grokRows(80, 10, now)
	view := strings.Join(lines, "\n")
	if strings.Contains(view, "product") || !strings.Contains(view, "SuperGrok Heavy") || !strings.Contains(view, "42%") {
		t.Fatal(view)
	}
	p.input(inputEvent{key: '\t'})
	if p.index != 2 {
		t.Fatal("Grok switched billing periods")
	}
	p.input(inputEvent{pasted: true, line: "build"})
	lines, _, _ = p.grokRows(80, 40, now)
	view = strings.Join(lines, "\n")
	if !strings.HasPrefix(view, "Usage 1 ") || strings.Contains(view, "chat") || !strings.Contains(view, "grok build") {
		t.Fatal(view)
	}
	p.input(inputEvent{key: 'z'})
	lines, _, _ = p.grokRows(80, 40, now)
	view = strings.Join(lines, "\n")
	if !strings.HasPrefix(view, "Usage 0 ") || !strings.Contains(view, "No matching products") {
		t.Fatal(view)
	}
}

func TestGrokUsagePlanAndStates(t *testing.T) {
	now := time.Now()
	p := grokPanelFixture(now)
	view := func() string { lines, _, _ := p.grokRows(100, 40, now); return strings.Join(lines, "\n") }
	off := false
	p.report.Grok.Settings.OnDemand = &off
	if s := view(); !strings.Contains(s, "$12.50   off") {
		t.Fatal(s)
	}
	url := "https://console.x.ai/team/usage"
	p.report.Grok.Settings.URL = &url
	if s := view(); !strings.Contains(s, "managed by your team: "+url) || strings.Contains(s, "product") || strings.Contains(s, "limit") {
		t.Fatal(s)
	}
	p.report.Grok = &gateway.GrokUsage{}
	if s := view(); !strings.Contains(s, "no billing data for this plan") {
		t.Fatal(s)
	}
	reason := "network"
	p.report.Status, p.report.Reason = "failed", &reason
	if s := view(); !strings.Contains(s, "couldn't reach Grok, last updated 2m ago") {
		t.Fatal(s)
	}
	p.report = gateway.UsageReport{Source: "grok", Status: "fetching"}
	if s := view(); !strings.Contains(s, "fetching usage from Grok") {
		t.Fatal(s)
	}
}
