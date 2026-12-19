package gateway

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

type CodexProfile struct {
	Name          *string       `json:"name"`
	AsOf          *int64        `json:"as_of_day"`
	Lifetime      *uint64       `json:"lifetime_tokens"`
	Peak          *uint64       `json:"peak_day_tokens"`
	Longest       *uint64       `json:"longest_turn_seconds"`
	Streak        *uint64       `json:"streak_days"`
	Best          *uint64       `json:"best_streak_days"`
	Chats         *uint64       `json:"chats"`
	Fast          *float64      `json:"fast_mode_percent"`
	Reasoning     *string       `json:"reasoning"`
	ReasonPercent *float64      `json:"reasoning_percent"`
	Days          []activityDay `json:"days"`
}
type activityDay struct {
	Day    int64  `json:"day"`
	Tokens uint64 `json:"tokens"`
}
type CodexBreakdown struct {
	Days []breakdownDay `json:"days"`
}
type breakdownDay struct {
	Day      int64          `json:"day"`
	Models   []modelValue   `json:"models"`
	Surfaces []surfaceValue `json:"surfaces"`
}
type modelValue struct {
	Model string  `json:"model"`
	Speed string  `json:"speed"`
	Value float64 `json:"value"`
}
type surfaceValue struct {
	Surface string  `json:"surface"`
	Value   float64 `json:"value"`
}

func dayNumber(s string) *int64 {
	t, err := time.Parse(time.DateOnly, s)
	if err != nil {
		return nil
	}
	day := t.Unix() / 86400
	return &day
}
func shortUsageText(s string) *string {
	if s == "" || len(s) > 64 {
		return nil
	}
	return &s
}

// Codex profile counts may arrive as decimal or exponent-form JSON numbers.
type profileCount uint64

func (n *profileCount) UnmarshalJSON(data []byte) error {
	var v float64
	if json.Unmarshal(data, &v) != nil || v < 0 || v > 1e17 {
		return errUsageResponse
	}
	*n = profileCount(v)
	return nil
}

func parseCodexProfile(body []byte) *CodexProfile {
	var wire struct {
		Profile struct {
			Display  string `json:"display_name"`
			Username string
		}
		Metadata struct {
			Date string `json:"stats_as_of"`
		}
		Stats *struct {
			Lifetime      *profileCount `json:"lifetime_tokens"`
			Peak          *profileCount `json:"peak_daily_tokens"`
			Longest       *profileCount `json:"longest_running_turn_sec"`
			Streak        *profileCount `json:"current_streak_days"`
			Best          *profileCount `json:"longest_streak_days"`
			Chats         *profileCount `json:"total_threads"`
			Fast          *float64      `json:"fast_mode_usage_percentage"`
			Reasoning     string        `json:"most_used_reasoning_effort"`
			ReasonPercent *float64      `json:"most_used_reasoning_effort_percentage"`
			Buckets       []struct {
				Date   string `json:"start_date"`
				Tokens profileCount
			} `json:"daily_usage_buckets"`
		}
	}
	if json.Unmarshal(body, &wire) != nil || wire.Stats == nil {
		return nil
	}
	s := wire.Stats
	for _, v := range []*float64{s.Fast, s.ReasonPercent} {
		if v != nil && (*v < 0 || *v > 100) {
			return nil
		}
	}
	p := &CodexProfile{Name: shortUsageText(wire.Profile.Display), AsOf: dayNumber(wire.Metadata.Date), Lifetime: (*uint64)(s.Lifetime), Peak: (*uint64)(s.Peak), Longest: (*uint64)(s.Longest), Streak: (*uint64)(s.Streak), Best: (*uint64)(s.Best), Chats: (*uint64)(s.Chats), Fast: s.Fast, Reasoning: shortUsageText(s.Reasoning), ReasonPercent: s.ReasonPercent, Days: []activityDay{}}
	if p.Name == nil {
		p.Name = shortUsageText(wire.Profile.Username)
	}
	for _, b := range s.Buckets {
		d := dayNumber(b.Date)
		if d == nil {
			return nil
		}
		p.Days = append(p.Days, activityDay{*d, uint64(b.Tokens)})
	}
	sort.SliceStable(p.Days, func(i, j int) bool { return p.Days[i].Day < p.Days[j].Day })
	p.Days = p.Days[max(0, len(p.Days)-62):]
	return p
}

func parseCodexBreakdown(body []byte) *CodexBreakdown {
	var wire struct {
		Data *[]struct {
			Date   string
			Models []struct {
				Model, Speed string
				Credits      *float64
			}
			Surfaces map[string]float64 `json:"product_surface_usage_values"`
		}
	}
	if json.Unmarshal(body, &wire) != nil || wire.Data == nil {
		return nil
	}
	result := &CodexBreakdown{Days: []breakdownDay{}}
	for _, row := range *wire.Data {
		n := dayNumber(row.Date)
		if n == nil {
			return nil
		}
		d := breakdownDay{Day: *n, Models: []modelValue{}, Surfaces: []surfaceValue{}}
		for _, m := range row.Models {
			if shortUsageText(m.Model) == nil || m.Credits == nil {
				continue
			}
			if *m.Credits < 0 || *m.Credits > 1e12 {
				return nil
			}
			if *m.Credits == 0 || len(d.Models) >= 32 {
				continue
			}
			if shortUsageText(m.Speed) == nil {
				m.Speed = "standard"
			}
			d.Models = append(d.Models, modelValue{m.Model, m.Speed, *m.Credits})
		}
		var names []string
		for name, v := range row.Surfaces {
			if v < 0 || v > 1e12 {
				return nil
			}
			if shortUsageText(name) != nil && v > 0 {
				names = append(names, name)
			}
		}
		sort.Strings(names)
		for _, name := range names[:min(32, len(names))] {
			d.Surfaces = append(d.Surfaces, surfaceValue{name, row.Surfaces[name]})
		}
		result.Days = append(result.Days, d)
	}
	sort.SliceStable(result.Days, func(i, j int) bool { return result.Days[i].Day < result.Days[j].Day })
	result.Days = result.Days[max(0, len(result.Days)-62):]
	return result
}

func countText(v *uint64) string {
	if v == nil {
		return "-"
	}
	return strconv.FormatUint(*v, 10)
}
func (p *CodexProfile) tokens(first, last int64) string {
	return countText(p.PeriodTokens(first, last))
}

// PeriodTokens returns nil when the profile does not cover the requested UTC days.
func (p *CodexProfile) PeriodTokens(first, last int64) *uint64 {
	if len(p.Days) == 0 || p.AsOf != nil && *p.AsOf < first {
		return nil
	}
	var sum uint64
	for _, d := range p.Days {
		if d.Day >= first && d.Day <= last {
			sum = addCount(sum, d.Tokens)
		}
	}
	return &sum
}

func (p *CodexProfile) text(b *strings.Builder, today, month int64) {
	fmt.Fprintf(b, "Tokens        %s today, %s 7d, %s month, %s lifetime\n", p.tokens(today, today), p.tokens(today-6, today), p.tokens(month, today), countText(p.Lifetime))
	longest := "-"
	if s := p.Longest; s != nil {
		longest = fmt.Sprintf("%dh %dm", *s/3600, *s%3600/60)
	}
	fmt.Fprintf(b, "Record        peak day %s tokens, longest chat %s, streak %s days (best %s), %s chats\n", countText(p.Peak), longest, countText(p.Streak), countText(p.Best), countText(p.Chats))
	fast, effort := "-", "-"
	if p.Fast != nil {
		fast = fmt.Sprintf("%.0f%%", *p.Fast)
	}
	if p.Reasoning != nil {
		effort = SafeLine(*p.Reasoning)
	}
	fmt.Fprintf(b, "Habits        fast mode %s, reasoning %s", fast, effort)
	if p.ReasonPercent != nil {
		fmt.Fprintf(b, " (%.0f%%)", *p.ReasonPercent)
	}
	b.WriteByte('\n')
}

type shareKey struct{ name, speed string }

func shareText(values map[shareKey]float64) string {
	var keys []shareKey
	var total float64
	for k, v := range values {
		keys = append(keys, k)
		total += v
	}
	if total <= 0 {
		return "none"
	}
	sort.Slice(keys, func(i, j int) bool {
		a, b := keys[i], keys[j]
		if values[a] != values[b] {
			return values[a] > values[b]
		}
		if a.name != b.name {
			return a.name < b.name
		}
		return a.speed < b.speed
	})
	var parts []string
	for _, k := range keys {
		name := SafeLine(k.name)
		if k.speed != "" {
			name += " " + SafeLine(k.speed)
		}
		pct := 100 * values[k] / total
		label := fmt.Sprintf("%.1f%%", pct)
		if pct < 0.05 {
			label = "<0.1%"
		}
		parts = append(parts, name+" "+label)
	}
	return strings.Join(parts, ", ")
}
func (bd *CodexBreakdown) totals(first, last int64) (map[shareKey]float64, map[shareKey]float64) {
	models, surfaces := map[shareKey]float64{}, map[shareKey]float64{}
	labels := map[string]string{"desktop_app": "desktop app", "work_desktop": "desktop app", "work_web": "web", "work_mobile": "mobile", "vscode": "vs code", "github_code_review": "code review", "agent_identity": "agents", "unknown": "other"}
	add := func(rows map[shareKey]float64, k shareKey, v float64) {
		if _, ok := rows[k]; ok || len(rows) < 32 {
			rows[k] += v
		}
	}
	for _, d := range bd.Days {
		if d.Day < first || d.Day > last {
			continue
		}
		for _, m := range d.Models {
			add(models, shareKey{m.Model, m.Speed}, m.Value)
		}
		for _, s := range d.Surfaces {
			name := labels[s.Surface]
			if name == "" {
				name = s.Surface
			}
			add(surfaces, shareKey{name, ""}, s.Value)
		}
	}
	return models, surfaces
}
func (bd *CodexBreakdown) text(b *strings.Builder, period string, first, last int64) {
	models, surfaces := bd.totals(first, last)
	fmt.Fprintf(b, "Share by model (%s): %s\nShare by surface (%s): %s\n", period, shareText(models), period, shareText(surfaces))
}

type CodexShare struct {
	Model, Speed string
	Percent      float64
}

func (u *CodexUsage) ModelShares(period string, now time.Time) []CodexShare {
	models, _ := u.ActivityShares(period, now)
	return models
}

// ActivityShares returns the model and surface distributions for a UTC
// period. The dashboard uses "all" to keep column positions across periods.
func (u *CodexUsage) ActivityShares(period string, now time.Time) ([]CodexShare, []CodexShare) {
	if u.Breakdown == nil {
		return nil, nil
	}
	now = now.UTC()
	last := now.Unix() / 86400
	first := last - int64(now.Day()) + 1
	switch period {
	case "all":
		first = -1 << 63
	case "today":
		first = last
	case "7d":
		first = last - 6
	}
	models, surfaces := u.Breakdown.totals(first, last)
	return sortedShares(models), sortedShares(surfaces)
}

func sortedShares(values map[shareKey]float64) []CodexShare {
	var total float64
	for _, v := range values {
		total += v
	}
	if total <= 0 {
		return nil
	}
	rows := make([]CodexShare, 0, len(values))
	for k, v := range values {
		rows = append(rows, CodexShare{k.name, k.speed, 100 * v / total})
	}
	sort.Slice(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if a.Percent != b.Percent {
			return a.Percent > b.Percent
		}
		if a.Model != b.Model {
			return a.Model < b.Model
		}
		return a.Speed < b.Speed
	})
	return rows
}
