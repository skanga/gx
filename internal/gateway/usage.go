package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"gx/internal/filelock"
	"gx/internal/localtime"
)

type UsageTotals struct {
	Total     uint64  `json:"total_tokens"`
	Input     uint64  `json:"input_tokens"`
	Output    uint64  `json:"output_tokens"`
	Read      uint64  `json:"cache_read_tokens"`
	Write     uint64  `json:"cache_write_tokens"`
	Reasoning uint64  `json:"reasoning_tokens"`
	Requests  uint64  `json:"request_count"`
	Spend     float64 `json:"spend"`
}

type ModelUsage struct {
	Model  string      `json:"model"`
	Totals UsageTotals `json:"totals"`
}

type UsageReport struct {
	days    *usageDays
	account [32]byte
	Label   string       `json:"-"`
	Kind    string       `json:"kind"`
	Schema  int          `json:"schema_version"`
	Source  string       `json:"source"`
	Period  string       `json:"period"`
	Status  string       `json:"status"`
	Reason  *string      `json:"reason"`
	Fetched *int64       `json:"fetched_at_ms"`
	Budget  *UsageBudget `json:"budget"`
	Totals  UsageTotals  `json:"totals"`
	Models  []ModelUsage `json:"models"`
	Codex   *CodexUsage  `json:"codex"`
	Grok    *GrokUsage   `json:"grok"`
}

type UsageBudget struct {
	Limit  float64 `json:"limit"`
	Spent  float64 `json:"spent"`
	Period string  `json:"period"`
}

func addCount(a, b uint64) uint64 {
	if b > math.MaxUint64-a {
		return math.MaxUint64
	}
	return a + b
}

// SumUsage aggregates a visible or hidden subset of dashboard models.
func SumUsage(rows []ModelUsage) UsageTotals {
	var sum UsageTotals
	for _, m := range rows {
		sum.add(m.Totals)
	}
	return sum
}

func (t *UsageTotals) add(v UsageTotals) {
	t.Input = addCount(t.Input, v.Input)
	t.Output = addCount(t.Output, v.Output)
	t.Read = addCount(t.Read, v.Read)
	t.Write = addCount(t.Write, v.Write)
	t.Total = addCount(addCount(t.Input, t.Output), addCount(t.Read, t.Write))
	t.Requests = addCount(t.Requests, v.Requests)
	t.Reasoning = addCount(t.Reasoning, v.Reasoning)
	t.Spend += v.Spend
}

// Gateway counts can arrive as integer or decimal JSON numbers.
type reportCount uint64

func (c *reportCount) UnmarshalJSON(raw []byte) error {
	if string(raw) == "null" {
		*c = 0
		return nil
	}
	if n, err := strconv.ParseUint(string(raw), 10, 63); err == nil {
		*c = reportCount(n)
		return nil
	}
	n, err := strconv.ParseFloat(string(raw), 64)
	if err != nil || n < 0 || n > 1e18 {
		return errors.New("invalid report count")
	}
	*c = reportCount(n)
	return nil
}

// Performance stores request-weighted sums so cached and live ranges can be combined.
type UsagePerformance struct {
	Requests, TTFTRequests, TPSRequests uint64
	Hit, Errors, TTFT, TPS              float64
}

func (p *UsagePerformance) add(x UsagePerformance) {
	p.Requests = addCount(p.Requests, x.Requests)
	p.TTFTRequests = addCount(p.TTFTRequests, x.TTFTRequests)
	p.TPSRequests = addCount(p.TPSRequests, x.TPSRequests)
	p.Hit += x.Hit
	p.Errors += x.Errors
	p.TTFT += x.TTFT
	p.TPS += x.TPS
}
func (r UsageReport) Performance(period, model string) UsagePerformance {
	var result UsagePerformance
	if r.days == nil {
		return result
	}
	for _, p := range r.days.visiblePeriods(period) {
		result.add(r.days.Performance[p][model])
	}
	return result
}
func parseUsageRows(body []byte) ([]ModelUsage, map[string]UsagePerformance, error) {
	var payload struct {
		Results *[]struct {
			Model     string
			Cost      *float64    `json:"total_cost"`
			Input     reportCount `json:"input_tokens"`
			Output    reportCount `json:"output_tokens"`
			Read      reportCount `json:"cached_input_tokens"`
			Write     reportCount `json:"cache_creation_input_tokens"`
			Reasoning reportCount `json:"reasoning_tokens"`
			Requests  reportCount `json:"request_count"`
			Hit       float64     `json:"cache_hit_pct"`
			Failures  float64     `json:"http_failure_pct"`
			Malformed float64     `json:"malformed_response_pct"`
			TTFT      *float64    `json:"p90_ttft_ms"`
			TPS       *float64    `json:"p90_tps"`
		}
	}
	bad := errors.New("bad_response")
	if json.Unmarshal(body, &payload) != nil || payload.Results == nil {
		return nil, nil, bad
	}
	byModel := map[string]UsageTotals{}
	perf := map[string]UsagePerformance{}
	var totals UsageTotals
	for _, row := range *payload.Results {
		if row.Model == "" || len(row.Model) > 1024 || row.Cost == nil || *row.Cost < 0 {
			return nil, nil, bad
		}
		v := UsageTotals{Input: uint64(row.Input), Output: uint64(row.Output), Read: uint64(row.Read), Write: uint64(row.Write), Reasoning: uint64(row.Reasoning), Requests: uint64(row.Requests), Spend: *row.Cost}
		n := float64(row.Requests)
		perfRow := UsagePerformance{Requests: v.Requests, Hit: row.Hit * n, Errors: (row.Failures + row.Malformed) * n}
		if row.Hit < 0 || row.Failures < 0 || row.Malformed < 0 {
			return nil, nil, bad
		}
		if row.TTFT != nil {
			if *row.TTFT < 0 {
				return nil, nil, bad
			}
			perfRow.TTFT = *row.TTFT * n
			perfRow.TTFTRequests = v.Requests
		}
		if row.TPS != nil {
			if *row.TPS < 0 {
				return nil, nil, bad
			}
			perfRow.TPS = *row.TPS * n
			perfRow.TPSRequests = v.Requests
		}
		p := perf[row.Model]
		p.add(perfRow)
		if math.IsInf(p.Hit+p.Errors+p.TTFT+p.TPS, 0) {
			return nil, nil, bad
		}
		perf[row.Model] = p
		perModel := byModel[row.Model]
		perModel.add(v)
		byModel[row.Model] = perModel
		totals.add(v)
		if len(byModel) > 256 || math.IsInf(totals.Spend, 0) {
			return nil, nil, bad
		}
	}
	rows := make([]ModelUsage, 0, len(byModel))
	for name, t := range byModel {
		rows = append(rows, ModelUsage{name, t})
	}
	sortUsage(rows)
	return rows, perf, nil
}

func sortUsage(rows []ModelUsage) {
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Totals.Spend == rows[j].Totals.Spend {
			return rows[i].Model < rows[j].Model
		}
		return rows[i].Totals.Spend > rows[j].Totals.Spend
	})
}

func usageGet(ctx context.Context, endpoint string, auth RequestAuth) ([]byte, string) {
	return accountUsageGet(ctx, endpoint, auth, "", "", 1<<20)
}

func accountUsageGet(ctx context.Context, endpoint string, auth RequestAuth, accountHeader, account string, limit int64) ([]byte, string) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, "network"
	}
	req.Header.Set("Authorization", "Bearer "+auth.Key)
	req.Header.Set("Accept", "application/json")
	if auth.Team != "" {
		req.Header.Set("x-vercel-ai-gateway-team", auth.Team)
	}
	if account != "" {
		req.Header.Set(accountHeader, account)
		if accountHeader == "x-userid" {
			req.Header.Set("X-XAI-Token-Auth", "xai-grok-cli")
			req.Header.Set("x-grok-client-identifier", "gx")
		}
	}
	resp, err := gatewayHTTPClient().Do(req)
	if err != nil {
		return nil, "network"
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case 200:
	case 401, 403:
		return nil, "refused"
	case 402, 404:
		return nil, "not_available"
	case 429:
		return nil, "rate_limited"
	default:
		if resp.StatusCode >= 500 {
			return nil, "server"
		}
		return nil, "bad_response"
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || int64(len(body)) > limit {
		return nil, "bad_response"
	}
	return body, ""
}

func (r *UsageReport) problem(status, reason string) UsageReport {
	r.Status, r.Reason = status, &reason
	return *r
}

type usageDays struct {
	stale       map[string]string // UTC source day of each retained range
	Performance map[string]map[string]UsagePerformance
	Day         string
	At          int64
	Ranges      map[string][]ModelUsage
	Budget      *UsageBudget
}

func (d usageDays) visiblePeriods(period string) []string {
	if period == "today" {
		return []string{"today"}
	}
	if _, ok := d.Ranges[period]; !ok {
		return nil
	}
	if d.stale[period] != "" {
		return []string{period}
	}
	return []string{"today", period}
}

// Reports use today's live numbers plus the completed days of the selected period.
func (cache usageDays) report(r UsageReport) UsageReport {
	r.Models = []ModelUsage{}
	r.Totals = UsageTotals{}
	r.Budget = cache.Budget
	r.Fetched = nil
	periods := cache.visiblePeriods(r.Period)
	if len(periods) > 0 && periods[0] == "today" && cache.At != 0 {
		r.Fetched = &cache.At
	}
	rows := map[string]UsageTotals{}
	for _, p := range periods {
		for _, row := range cache.Ranges[p] {
			v := rows[row.Model]
			v.add(row.Totals)
			rows[row.Model] = v
			r.Totals.add(row.Totals)
		}
	}
	for name, v := range rows {
		r.Models = append(r.Models, ModelUsage{name, v})
	}
	sortUsage(r.Models)
	return r
}

// UsageProgress receives snapshots that remain safe to read while the next request runs.
type UsageProgress func(UsageReport)

func (publish UsageProgress) snapshot(r UsageReport) {
	if publish == nil {
		return
	}
	r.Status = "fetching"
	if r.Fetched != nil {
		at := *r.Fetched
		r.Fetched = &at
	}
	if r.days != nil {
		d := *r.days
		// Range slices and the inner metric maps are replaced, never mutated.
		d.Ranges = maps.Clone(d.Ranges)
		d.Performance = maps.Clone(d.Performance)
		d.stale = maps.Clone(d.stale)
		r.days = &d
	}
	if r.Codex != nil {
		u := *r.Codex
		r.Codex = &u
	}
	publish(r)
}

func (r UsageReport) HasPeriod(period string) bool {
	if r.days == nil {
		return r.Codex != nil || r.Grok != nil
	}
	_, ok := r.days.Ranges[period]
	return ok && r.days.stale[period] == ""
}

// HasRows reports whether the dashboard has a snapshot, including a
// completed range retained while its replacement is still in flight.
func (r UsageReport) HasRows(period string) bool {
	if r.days == nil {
		return r.HasPeriod(period)
	}
	_, ok := r.days.Ranges[period]
	return ok
}

// DashboardSnapshot merges only completed-day ranges from the same account.
// Today's live counters must never be added to a range from another UTC day.
func (r UsageReport) DashboardSnapshot(previous UsageReport, now time.Time) UsageReport {
	if r.days == nil {
		return r
	}
	day := now.UTC().Format(time.DateOnly)
	d := usageDays{Day: day, Ranges: map[string][]ModelUsage{}, Performance: map[string]map[string]UsagePerformance{}, stale: map[string]string{}}
	sources := []*usageDays{r.days}
	if previous.days != nil && previous.account == r.account {
		sources = append(sources, previous.days)
	}
	for _, src := range sources {
		if src.Day == day {
			if rows, ok := src.Ranges["today"]; ok && src.At > d.At {
				d.Ranges["today"], d.Performance["today"], d.At = rows, src.Performance["today"], src.At
			}
			if d.Budget == nil {
				d.Budget = src.Budget
			}
		}
		for _, period := range []string{"7d", "month"} {
			rows, ok := src.Ranges[period]
			from := src.stale[period]
			if from == "" {
				from = src.Day
			}
			if !ok || from > day {
				continue
			}
			if _, exists := d.Ranges[period]; exists && (d.stale[period] == "" || d.stale[period] >= from) {
				continue
			}
			d.Ranges[period], d.Performance[period] = rows, src.Performance[period]
			if from < day {
				d.stale[period] = from
			} else {
				delete(d.stale, period)
			}
		}
	}
	r.days = &d
	return d.report(r)
}

// ForPeriod selects a view of the same account snapshot without another request.
func (r UsageReport) ForPeriod(period string) UsageReport {
	r.Period = period
	if r.days != nil {
		if r.Status == "fetching" && !r.HasRows(period) {
			r.Models, r.Totals, r.Fetched = []ModelUsage{}, UsageTotals{}, nil
			return r
		}
		return r.days.report(r)
	}
	return r
}

func FetchUsage(ctx context.Context, period, provider string, progress UsageProgress) UsageReport {
	return fetchUsageAt(ctx, period, provider, time.Now().UTC(), progress)
}

func fetchUsageAt(ctx context.Context, period, provider string, now time.Time, progress UsageProgress) UsageReport {
	r := UsageReport{Kind: "usage", Schema: 2, Source: "ai_gateway", Period: period, Models: []ModelUsage{}}
	if provider != "" && provider != "gateway" {
		return r.problem("unavailable", "unsupported_provider")
	}
	auth, err := RequestCredential(ctx)
	if err != nil {
		return r.problem("unavailable", "refresh_needed")
	}
	if auth.Key == "" {
		return r.problem("unavailable", "no_gateway_sign_in")
	}
	if auth.Source == "Vercel OIDC" {
		return r.problem("unavailable", "unsupported_provider")
	}
	origin, err := Origin()
	if err != nil {
		return r.problem("failed", "network")
	}

	result := fetchGatewayReport(ctx, r, origin, auth, now, progress)
	// A different process may have renewed this login during the fetch.
	// Restart the whole report once, after releasing the cache lock.
	if result.Reason != nil && *result.Reason == "refused" && ctx.Err() == nil {
		if next, ok := auth.StoredReplacement(); ok {
			return fetchGatewayReport(ctx, r, origin, next, now, progress)
		}
	}
	return result
}

func fetchGatewayReport(ctx context.Context, r UsageReport, origin string, auth RequestAuth, now time.Time, progress UsageProgress) UsageReport {
	today := now.Format(time.DateOnly)
	r.Label = map[string]string{"API key": "API key (AI_GATEWAY_API_KEY)", "stored API key": "API key (stored)", "Vercel login": auth.DisplayTeam() + " (gx login)"}[auth.Source]
	member := auth.Source == "Vercel login"
	if member && auth.Team == "" {
		return r.problem("unavailable", "no_team")
	}
	path, err := keyPath()
	if err != nil {
		return r.problem("failed", "cache")
	}
	identity := auth.Key
	if member {
		identity = auth.loginID
	}
	id := sha256.Sum256([]byte(origin + "\x00" + auth.Source + "\x00" + identity + "\x00" + auth.Team))
	r.account = id
	path = filepath.Join(filepath.Dir(path), "usage-cache", fmt.Sprintf("%x.json", id))
	lock, err := filelock.ForPath(ctx, path)
	if err != nil {
		return r.problem("failed", "cache")
	}
	defer lock.Close()
	var cache usageDays
	if raw, err := ReadPrivateFile(path, 2<<20); err == nil {
		if err := json.Unmarshal(raw, &cache); err != nil {
			cache = usageDays{}
		}
	}
	if cache.Day != "" && cache.Day < today && cache.Ranges != nil {
		cache.stale = map[string]string{"month": cache.Day, "7d": cache.Day}
		delete(cache.Ranges, "today")
		delete(cache.Performance, "today")
		cache.At = 0
		cache.Day = today
	}
	if cache.Day != today || cache.Ranges == nil {
		cache = usageDays{Day: today, Ranges: map[string][]ModelUsage{}}
	}
	if cache.Performance == nil {
		cache.Performance = map[string]map[string]UsagePerformance{}
	}
	r.days = &cache
	r = cache.report(r)
	if cache.At != 0 || len(cache.Ranges) > 0 {
		progress.snapshot(r)
	}
	first := now.AddDate(0, 0, 1-now.Day())
	starts := []time.Time{now, now.AddDate(0, 0, -6), first}
	periods := []string{"today", "7d", "month"}
	yesterday := now.AddDate(0, 0, -1)
	for i, start := range starts {
		name := periods[i]
		end := yesterday
		if name == "today" {
			end = now
		} else if _, ok := cache.Ranges[name]; ok && cache.stale[name] == "" {
			continue
		}
		rows := []ModelUsage{}
		if !start.After(end) {
			q := url.Values{"start_date": {start.Format(time.DateOnly)}, "end_date": {end.Format(time.DateOnly)}, "group_by": {"model"}}
			if member {
				q.Set("metered_scope", "user")
			} else {
				q.Set("api_key_id", "self")
			}
			body, reason := usageGet(ctx, origin+"/v1/report?"+q.Encode(), auth)
			if reason != "" {
				return r.problem("failed", reason)
			}
			var perf map[string]UsagePerformance
			rows, perf, err = parseUsageRows(body)
			if err != nil {
				return r.problem("failed", "bad_response")
			}
			cache.Performance[name] = perf
		}
		cache.Ranges[name] = rows
		delete(cache.stale, name)
		if name == "today" {
			cache.At = now.UnixMilli()
		}
		r = cache.report(r)
		progress.snapshot(r)
	}
	at := now.UnixMilli()
	cache.At = at
	r = cache.report(r)
	if math.IsInf(r.Totals.Spend, 0) {
		r.Models = []ModelUsage{}
		r.Totals = UsageTotals{}
		return r.problem("failed", "bad_response")
	}
	if member {
		if budget, ok := fetchUsageBudget(ctx, origin, auth, today); ok {
			r.Budget = budget
		}
	}
	cache.Budget = r.Budget
	raw, err := json.Marshal(cache)
	if err != nil || WritePrivateFile(path, raw) != nil {
		return r.problem("failed", "cache")
	}
	r.Status = "ready"
	return r
}

func fetchUsageBudget(ctx context.Context, origin string, auth RequestAuth, today string) (*UsageBudget, bool) {
	base := "https://api.vercel.com"
	if origin != defaultOrigin {
		base = origin
	}
	q := url.Values{"teamId": {auth.Team}, "scope": {"user"}, "start": {today}, "end": {today}}
	// The Vercel API receives the team in its query, unlike Gateway report requests.
	auth.Team = ""
	body, reason := usageGet(ctx, base+"/ai-gateway/usage-report?"+q.Encode(), auth)
	if reason != "" {
		return nil, false
	}
	var budget struct {
		Users []struct {
			Budget *struct {
				Limit  *float64 `json:"limitAmount"`
				Spent  *float64 `json:"currentSpend"`
				Period string   `json:"refreshPeriod"`
			}
		}
	}
	if json.Unmarshal(body, &budget) != nil {
		return nil, false
	}

	if len(budget.Users) > 0 && budget.Users[0].Budget != nil {
		b := budget.Users[0].Budget
		if b.Limit == nil || b.Spent == nil || *b.Limit < 0 || *b.Spent < 0 {
			return nil, false
		}
		switch b.Period {
		case "daily", "weekly", "monthly", "none":
		default:
			return nil, false
		}
		return &UsageBudget{*b.Limit, *b.Spent, b.Period}, true
	}
	return nil, true
}

func (r UsageReport) Text() string {
	if r.Source == "grok" {
		return r.grokText()
	}
	if r.Source == "chatgpt" {
		return r.codexText()
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Usage (%s, UTC) from AI Gateway", r.Period)
	if r.Fetched != nil {
		fmt.Fprintf(&b, ", updated %s", localtime.Format(*r.Fetched, "15:04 MST"))
	}
	b.WriteByte('\n')
	if r.Reason != nil {
		msg := map[string]string{
			"cache":                "Refresh failed: couldn't save the usage cache.",
			"no_gateway_sign_in":   "Usage needs an AI Gateway sign-in: run gx login or set an API key.",
			"no_team":              "Usage needs a team: run gx teams and pick one.",
			"unsupported_provider": "Usage isn't shown for this provider yet; it reads AI Gateway.",
			"refresh_needed":       "The sign-in needs a refresh: send a message in gx, then run gx usage again.",
			"network":              "Refresh failed: couldn't reach AI Gateway.",
			"refused":              "Refresh failed: AI Gateway refused this sign-in.",
			"not_available":        "Refresh failed: usage reports aren't available for this team.",
			"rate_limited":         "Refresh failed: rate limited, try again shortly.",
			"server":               "Refresh failed: AI Gateway error.",
			"bad_response":         "Refresh failed: unexpected AI Gateway response.",
		}
		fmt.Fprintln(&b, msg[*r.Reason])
	}
	if v := r.Budget; v != nil {
		fmt.Fprintf(&b, "Budget        $%.2f of $%.2f%s\n", v.Spent, v.Limit, map[string]string{"daily": " today", "weekly": " this week", "monthly": " this month"}[v.Period])
	}
	t := r.Totals
	fmt.Fprintf(&b, "Spend         $%.4f\nRequests      %d\nTokens        %d (input %d · output %d · cache read %d · cache write %d · reasoning %d)\n", t.Spend, t.Requests, t.Total, t.Input, t.Output, t.Read, t.Write, t.Reasoning)
	if len(r.Models) > 0 {
		b.WriteString("\nBy model\n")
	}
	for _, m := range r.Models {
		fmt.Fprintf(&b, "- %s  $%.4f  %d requests  %d tokens\n", SafeLine(m.Model), m.Totals.Spend, m.Totals.Requests, m.Totals.Total)
	}
	return b.String()
}
