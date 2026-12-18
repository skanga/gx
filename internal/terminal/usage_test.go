package terminal

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"gx/internal/gateway"
)

func TestCodexUsagePanelSearchDetailAndEscape(t *testing.T) {
	now := time.Now().UTC().Unix() / 86400
	var u gateway.CodexUsage
	err := json.Unmarshal([]byte(`{"plan":"pro","limits":[],"breakdown":{"days":[{"day":0,"models":[{"model":"one","speed":"fast","value":7},{"model":"two","speed":"standard","value":3}],"surfaces":[]}]}}`), &u)
	if err != nil {
		t.Fatal(err)
	}
	u.Breakdown.Days[0].Day = now
	p := usagePanel{index: 2, report: gateway.UsageReport{Source: "chatgpt", Status: "ready", Codex: &u}}
	view := func() string { return strings.Join(p.lines(80, 24), "\n") }
	if s := view(); !strings.Contains(s, "Usage 2  today  7d  [month]") || !strings.Contains(s, "one  fast  70.0%") {
		t.Fatal(s)
	}
	p.input(inputEvent{key: 't'})
	p.input(inputEvent{key: 'w'})
	if s := view(); !strings.Contains(s, "Usage 1") || !strings.Contains(s, "two  standard  30.0%") {
		t.Fatal(s)
	}
	p.input(inputEvent{key: '\r'})
	if s := view(); !strings.Contains(s, "model 1 of 1") || !strings.Contains(s, "standard · 30.0% of usage") {
		t.Fatal(s)
	}
	if close, _ := p.input(inputEvent{key: 27}); close || p.detail || p.query != "tw" {
		t.Fatal("detail Escape lost list")
	}
	if close, _ := p.input(inputEvent{key: 27}); !close {
		t.Fatal("list Escape did not close")
	}
}

// fx B1828 keeps the selected model when Ctrl+C clears the search.
func TestUsageClearSearchKeepsSelection(t *testing.T) {
	for _, detail := range []bool{false, true} {
		p := usagePanel{index: 2, detail: detail, query: "two", report: gateway.UsageReport{
			Status: "ready", Period: "month", Models: []gateway.ModelUsage{{Model: "one"}, {Model: "two"}},
		}}
		if close, refresh := p.input(inputEvent{key: 3}); close || refresh || p.query != "" || p.selected != 1 || p.detail != detail {
			t.Fatalf("clearing query: closed=%t refresh=%t query=%q selected=%d detail=%t", close, refresh, p.query, p.selected, p.detail)
		}
		if close, _ := p.input(inputEvent{key: 3}); !close {
			t.Fatal("second Ctrl+C should close usage")
		}
	}
}
