package terminal

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"gx/internal/gateway"
)

func TestCodexUsagePanelSearchAndEscape(t *testing.T) {
	now := time.Now().UTC().Unix() / 86400
	var u gateway.CodexUsage
	err := json.Unmarshal([]byte(`{"plan":"pro","limits":[],"breakdown":{"days":[{"day":0,"models":[{"model":"one","speed":"fast","value":7},{"model":"two","speed":"standard","value":3}],"surfaces":[]}]}}`), &u)
	if err != nil {
		t.Fatal(err)
	}
	u.Breakdown.Days[0].Day = now
	p := usagePanel{index: 2, report: gateway.UsageReport{Source: "chatgpt", Status: "ready", Codex: &u}}
	view := func() string { lines, _, _ := p.rows(80, 24); return strings.Join(lines, "\n") }
	if s := view(); !strings.Contains(s, "Usage 2  today  7d  [month]") || !strings.Contains(s, "one       fast      70.0%") {
		t.Fatal(s)
	}
	p.input(inputEvent{key: 't'})
	p.input(inputEvent{key: 'w'})
	if s := view(); !strings.Contains(s, "Usage 1") || !strings.Contains(s, "two       standard  30.0%") {
		t.Fatal(s)
	}
	p.input(inputEvent{key: '\r'})
	if s := view(); p.detail || strings.Contains(s, "enter detail") || strings.Contains(s, "> two") {
		t.Fatal(s)
	}
	if close, _ := p.input(inputEvent{key: 27}); !close {
		t.Fatal("list Escape did not close")
	}
}

// fx B1828 keeps the selected model when Ctrl+C clears the search.
func TestUsageClearSearchKeepsSelection(t *testing.T) {
	for _, detail := range []bool{false, true} {
		p := usagePanel{index: 2, detail: detail, report: gateway.UsageReport{
			Status: "ready", Period: "month", Models: []gateway.ModelUsage{{Model: "one"}, {Model: "two"}},
		}}
		p.query.setDraft("two")
		if close, refresh := p.input(inputEvent{key: 3}); close || refresh || len(p.query.text) != 0 || p.selected != 1 || p.detail != detail {
			t.Fatalf("clearing query: closed=%t refresh=%t query=%q selected=%d detail=%t", close, refresh, string(p.query.text), p.selected, p.detail)
		}
		if close, _ := p.input(inputEvent{key: 3}); !close {
			t.Fatal("second Ctrl+C should close usage")
		}
	}
}

func TestUsageQueryEditing(t *testing.T) {
	p := usagePanel{index: 2}
	press := func(keys ...key) {
		t.Helper()
		for _, k := range keys {
			if close, refresh := p.input(inputEvent{key: k}); close || refresh {
				t.Fatalf("key %d unexpectedly closed or refreshed the panel", k)
			}
		}
	}
	press('o', 'x', 'p', left, left, 4)
	if got := string(p.query.text); got != "op" || p.index != 2 {
		t.Fatalf("Ctrl+D at cursor: %q period %d", got, p.index)
	}
	p.input(inputEvent{pasted: true, line: "界"})
	lines, row, col := p.rows(50, 24)
	if lines[row] != "┃ o界p" || col != 5 {
		t.Fatalf("query %q at column %d", lines[row], col)
	}
	press(right, 21, left)
	if len(p.query.text) != 0 || p.index != 1 {
		t.Fatal("empty search did not restore period navigation")
	}
	press(25)
	if string(p.query.text) != "o界p" {
		t.Fatal("lost killed query")
	}
	p.close()
	press(25)
	if close, _ := p.input(inputEvent{key: 4}); !close || len(p.query.text) != 0 {
		t.Fatal("query state leaked across opens")
	}
}

func TestUsageQueryScrollsWithCursor(t *testing.T) {
	var p usagePanel
	p.input(inputEvent{pasted: true, line: strings.Repeat("x", 48) + "end"})
	lines, row, col := p.rows(18, 8)
	if !strings.HasSuffix(lines[row], "end") || col > 17 {
		t.Fatalf("end of query off screen: %q column %d", lines[row], col)
	}
	p.input(inputEvent{key: home})
	lines, row, col = p.rows(18, 8)
	if strings.HasSuffix(lines[row], "end") || col != 2 {
		t.Fatalf("start of query off screen: %q column %d", lines[row], col)
	}
}

func TestUsageRefreshFollowsModel(t *testing.T) {
	report := func(names ...string) gateway.UsageReport {
		r := gateway.UsageReport{Status: "ready", Period: "month"}
		for _, name := range names {
			r.Models = append(r.Models, gateway.ModelUsage{Model: name})
		}
		return r
	}
	p := usagePanel{index: 2, report: report("a", "b")}
	p.input(inputEvent{key: down})
	p.input(inputEvent{key: '\r'})
	p.replace(report("b", "a"))
	if !p.detail || p.selected != 0 {
		t.Fatal("lost b on refresh")
	}
	p.input(inputEvent{key: '\t'})
	if p.index != 2 || !p.detail {
		t.Fatal("detail changed period")
	}
	p.replace(report("a"))
	if p.detail {
		t.Fatal("detail switched to another model")
	}
	p.input(inputEvent{key: '\r'})
	p.input(inputEvent{key: 'a'})
	if p.detail {
		t.Fatal("search did not return to list")
	}
}

func TestCodexUsageScrollsShares(t *testing.T) {
	var u gateway.CodexUsage
	var models []map[string]any
	for _, name := range strings.Split("abcdefghijkl", "") {
		models = append(models, map[string]any{"model": name, "speed": "fast", "value": 1})
	}
	data, err := json.Marshal(map[string]any{"plan": "pro", "limits": []any{}, "breakdown": map[string]any{"days": []any{map[string]any{"day": time.Now().Unix() / 86400, "models": models, "surfaces": []any{}}}}})
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(data, &u); err != nil {
		t.Fatal(err)
	}
	p := usagePanel{index: 2, report: gateway.UsageReport{Source: "chatgpt", Status: "ready", Codex: &u}}
	tall, _, _ := p.rows(80, 40)
	if strings.Contains(strings.Join(tall, "\n"), "more") || !strings.HasPrefix(tall[14], "l ") {
		t.Fatal(tall)
	}
	check := func(first int, arrow string) {
		t.Helper()
		lines, _, _ := p.rows(80, 20)
		if p.first != first || !strings.Contains(strings.Join(strings.Fields(strings.Join(lines, "\n")), " "), arrow+" 2 more 16.7%") {
			t.Fatal(lines)
		}
	}
	check(0, "↓")
	p.input(inputEvent{key: down})
	check(1, "↓")
	p.replace(p.report)
	check(1, "↓")
	p.input(inputEvent{key: down})
	check(2, "↑")
	p.input(inputEvent{key: down})
	check(2, "↑")
	p.input(inputEvent{key: up})
	check(1, "↓")
	p.input(inputEvent{key: 'f'})
	lines, _, _ := p.rows(80, 40)
	if p.first != 0 || !strings.HasPrefix(lines[0], "Usage 1 ") {
		t.Fatal(lines)
	}
}

func TestUsageSearchAcrossProviders(t *testing.T) {
	var codex gateway.CodexUsage
	data := fmt.Sprintf(`{"plan":"pro","limits":[],"breakdown":{"days":[{"day":%d,"models":[{"model":"gpt-4o","speed":"fast","value":2},{"model":"google","speed":"fast","value":1}],"surfaces":[]}]}}`, time.Now().Unix()/86400)
	if err := json.Unmarshal([]byte(data), &codex); err != nil {
		t.Fatal(err)
	}
	for _, r := range []gateway.UsageReport{
		{Source: "chatgpt", Codex: &codex},
		{Source: "grok", Grok: &gateway.GrokUsage{Products: []gateway.GrokProduct{{Name: "gpt-4o"}, {Name: "google"}}}},
		{Source: "ai_gateway", Period: "month", Models: []gateway.ModelUsage{{Model: "gpt-4o"}, {Model: "google"}}},
	} {
		r.Status = "ready"
		for _, tc := range []struct {
			q           string
			gpt, google bool
		}{
			{"go", false, true}, {"GPT4", true, false}, {"4o gpt", true, false}, {"pto", false, false}, {"g", true, true},
		} {
			p := usagePanel{index: 2, report: r}
			p.query.text = []rune(tc.q)
			rows, _, _ := p.rows(100, 40)
			got := strings.Join(rows, "\n")
			if strings.Contains(got, "gpt-4o") != tc.gpt || strings.Contains(got, "google") != tc.google {
				t.Errorf("%s query %q:\n%s", r.Source, tc.q, got)
			}
		}
	}
}
