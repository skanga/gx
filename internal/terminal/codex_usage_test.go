package terminal

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"gx/internal/gateway"
)

func TestCodexPlanAndWindows(t *testing.T) {
	now := time.Now()
	first, second, past := now.Add(133*time.Minute).UnixMilli(), now.Add(76*time.Hour).UnixMilli(), now.Add(-time.Second).UnixMilli()
	u := &gateway.CodexUsage{Plan: "plus", SpendLimitReached: true, Credits: &gateway.CodexCredits{}, Limits: []gateway.CodexLimit{
		{Name: "codex", Primary: &gateway.CodexWindow{Used: 42, Seconds: 18000, Reset: &first}, Secondary: &gateway.CodexWindow{Used: 18, Seconds: 604800, Reset: &second}},
		{Name: "code review", Primary: &gateway.CodexWindow{Used: 100, Seconds: 604800, Reset: &past}},
	}}
	at := now.Add(-2 * time.Minute).UnixMilli()
	p := usagePanel{report: gateway.UsageReport{Source: "chatgpt", Status: "ready", Fetched: &at, Codex: u}}
	lines, _, _ := p.codexRows(80, 12, now)
	for i, want := range map[int]string{0: "Usage: codex (ChatGPT)" + strings.Repeat(" ", 43) + "updated 2m ago", 2: "plan          credits   spend limit", 3: "plus             none       reached", 5: "limit        window   used  resets", 6: "codex            5h    42%  in 2h 13m", 7: "codex            7d    18%  in 3d 4h", 8: "code review      7d   100%  now"} {
		if lines[i] != want {
			t.Errorf("row %d got %q want %q", i, lines[i], want)
		}
	}
}

// Mirrors fx's dashboard height tests. The last three terminal lines are
// reserved for the shortcut hint and terminal frame.
func TestCodexResponsiveDashboard(t *testing.T) {
	now := time.Date(2026, 5, 15, 12, 0, 0, 0, time.UTC)
	var u gateway.CodexUsage
	if err := json.Unmarshal([]byte(`{"plan":"business","credits":{"unlimited":true},
 "profile":{"name":"samdoe","lifetime_tokens":315700000000,"peak_day_tokens":11600000000,"streak_days":132,"chats":11374,"longest_turn_seconds":110460,"fast_mode_percent":67,"reasoning":"xhigh","reasoning_percent":85,"days":[{"tokens":39900000}]},
 "breakdown":{"days":[{"models":[{"model":"a","value":9},{"model":"b","value":8},{"model":"c","value":7},{"model":"d","value":6},{"model":"e","value":5},{"model":"f","value":4},{"model":"g","value":3},{"model":"h","value":2},{"model":"i","value":1}],"surfaces":[{"surface":"cli","value":3},{"surface":"desktop_app","value":1}]}]}}`), &u); err != nil {
		t.Fatal(err)
	}
	u.Profile.Days[0].Day = now.Unix() / 86400
	u.Breakdown.Days[0].Day = now.Unix()/86400 - 1
	at := now.UnixMilli()
	p := usagePanel{index: 2, report: gateway.UsageReport{Source: "chatgpt", Status: "ready", Codex: &u, Fetched: &at}}
	for _, size := range []int{30, 27, 24, 21, 15} {
		lines, _, _ := p.codexRows(81, size+3, now)
		view := strings.Join(lines, "\n")
		if len(lines) != size+1 || lines[size-1] != "business    unlimited   not reached" {
			t.Fatalf("height %d\n%s", size, view)
		}
		for text, minRows := range map[string]int{"39.9M": 15, "315.7B": 15, "where (month)": 24, "desktop app": 24, "75.0%": 24, "11.6B": 27, "132d": 27, "11,374": 27, "30h 41m": 27, "xhigh 85%": 30, "67%": 30} {
			if strings.Contains(view, text) != (size >= minRows) {
				t.Fatalf("height %d %q\n%s", size, text, view)
			}
		}
		if size == 15 && !strings.HasPrefix(lines[11], "↓ 7 more") {
			t.Fatal(lines)
		}
	}
	p.input(inputEvent{key: '\t'})
	lines, _, _ := p.codexRows(81, 40, now)
	if lines[9] != "  no Codex usage reported today" || !strings.HasPrefix(lines[19], "where (today)") || !strings.HasSuffix(lines[20], "-") {
		t.Fatal(lines)
	}
	p.input(inputEvent{key: backTab})
	p.input(inputEvent{key: 'z'})
	lines, _, _ = p.codexRows(81, 40, now)
	if lines[9] != "  No matching models" || !strings.HasPrefix(lines[0], "Usage 0 ") {
		t.Fatal(lines)
	}
}
