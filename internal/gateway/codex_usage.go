package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gx/internal/filelock"
	"gx/internal/localtime"
)

type CodexUsage struct {
	Plan              string          `json:"plan"`
	Limits            []CodexLimit    `json:"limits"`
	Credits           *CodexCredits   `json:"credits"`
	SpendLimitReached bool            `json:"spend_limit_reached"`
	Profile           *CodexProfile   `json:"profile"`
	Breakdown         *CodexBreakdown `json:"breakdown"`
}
type CodexLimit struct {
	Name      string       `json:"name"`
	Reached   bool         `json:"reached"`
	Primary   *CodexWindow `json:"primary"`
	Secondary *CodexWindow `json:"secondary"`
}
type CodexWindow struct {
	Used    float64 `json:"used_percent"`
	Seconds int64   `json:"window_seconds"`
	Reset   *int64  `json:"resets_at_ms"`
}
type CodexCredits struct {
	Has       bool    `json:"has_credits"`
	Unlimited bool    `json:"unlimited"`
	Balance   *string `json:"balance"`
}

type windowWire struct {
	Used    *float64 `json:"used_percent"`
	Seconds *float64 `json:"limit_window_seconds"`
	Reset   *float64 `json:"reset_at"`
	After   *float64 `json:"reset_after_seconds"`
}

var errUsageResponse = errors.New("bad_response")

func (w *windowWire) window(now int64) (*CodexWindow, error) {
	if w == nil {
		return nil, nil
	}
	if w.Used == nil || w.Seconds == nil {
		return nil, errUsageResponse
	}
	for _, n := range []*float64{w.Used, w.Seconds, w.Reset, w.After} {
		if n != nil && (*n < 0 || *n > 1e12) {
			return nil, errUsageResponse
		}
	}
	v := &CodexWindow{Used: *w.Used, Seconds: int64(*w.Seconds)}
	if w.Reset != nil {
		at := int64(*w.Reset * 1000)
		v.Reset = &at
	} else if w.After != nil {
		at := now + int64(*w.After*1000)
		v.Reset = &at
	}
	return v, nil
}

type limitWire struct {
	Reached   bool        `json:"limit_reached"`
	Primary   *windowWire `json:"primary_window"`
	Secondary *windowWire `json:"secondary_window"`
}

func (u *CodexUsage) add(name string, l *limitWire, now int64) error {
	if name == "" || len(name) > 64 {
		return errUsageResponse
	}
	if l == nil {
		return nil
	}
	p, err := l.Primary.window(now)
	if err != nil {
		return err
	}
	s, err := l.Secondary.window(now)
	if err != nil {
		return err
	}
	u.Limits = append(u.Limits, CodexLimit{name, l.Reached, p, s})
	return nil
}
func parseCodexUsage(body []byte, now int64) (*CodexUsage, error) {
	var raw struct {
		Plan   string     `json:"plan_type"`
		Main   *limitWire `json:"rate_limit"`
		Review *limitWire `json:"code_review_rate_limit"`
		Extra  []struct {
			Name  string     `json:"limit_name"`
			Limit *limitWire `json:"rate_limit"`
		} `json:"additional_rate_limits"`
		Credits *struct {
			Has       bool `json:"has_credits"`
			Unlimited bool
			Balance   json.RawMessage
		}
		Spend struct{ Reached bool } `json:"spend_control"`
	}
	if json.Unmarshal(body, &raw) != nil || len(raw.Plan) == 0 || len(raw.Plan) > 64 {
		return nil, errUsageResponse
	}
	u := &CodexUsage{Plan: raw.Plan, SpendLimitReached: raw.Spend.Reached, Limits: []CodexLimit{}}
	if err := u.add("codex", raw.Main, now); err != nil {
		return nil, err
	}
	if err := u.add("code review", raw.Review, now); err != nil {
		return nil, err
	}
	for _, x := range raw.Extra {
		if len(u.Limits) == 16 {
			break
		}
		if err := u.add(x.Name, x.Limit, now); err != nil {
			return nil, err
		}
	}
	if c := raw.Credits; c != nil {
		u.Credits = &CodexCredits{Has: c.Has, Unlimited: c.Unlimited}
		if len(c.Balance) > 0 && string(c.Balance) != "null" {
			var text string
			if json.Unmarshal(c.Balance, &text) != nil {
				var n float64
				if json.Unmarshal(c.Balance, &n) != nil || n < 0 || n > 1e12 {
					return nil, errUsageResponse
				}
				text = strconv.FormatFloat(n, 'f', -1, 64)
			}
			if len(text) == 0 || len(text) > 64 {
				return nil, errUsageResponse
			}
			u.Credits.Balance = &text
		}
	}
	return u, nil
}

const whamOrigin = "https://chatgpt.com/backend-api/wham"

func FetchCodexUsage(ctx context.Context, period, token, account string, progress UsageProgress) UsageReport {
	r := UsageReport{Kind: "usage", Schema: 2, Period: period, Source: "chatgpt", Models: []ModelUsage{}}
	path, err := keyPath()
	if err != nil {
		return r.problem("failed", "cache")
	}
	id := sha256.Sum256([]byte("codex\x00" + account))
	path = filepath.Join(filepath.Dir(path), "usage-cache", fmt.Sprintf("%x.json", id))
	lock, err := filelock.ForPath(ctx, path)
	if err != nil {
		return r.problem("failed", "cache")
	}
	defer lock.Close()
	var cache struct {
		At    int64
		Usage *CodexUsage
	}
	if data, err := ReadPrivateFile(path, 2<<20); err == nil && json.Unmarshal(data, &cache) == nil && cache.At > 0 && cache.Usage != nil {
		r.Codex = cache.Usage
		at := cache.At
		r.Fetched = &at
	}
	progress.snapshot(r)
	body, reason := accountUsageGet(ctx, whamOrigin+"/usage", RequestAuth{Key: token}, "ChatGPT-Account-ID", account, 256<<10)
	if reason != "" {
		return r.problem("failed", reason)
	}
	now := time.Now().UnixMilli()
	u, err := parseCodexUsage(body, now)
	if err != nil {
		return r.problem("failed", "bad_response")
	}
	if r.Codex != nil {
		u.Profile, u.Breakdown = r.Codex.Profile, r.Codex.Breakdown
	}
	r.Codex, r.Fetched = u, &now
	progress.snapshot(r)
	get := func(path string) ([]byte, string) {
		return accountUsageGet(ctx, whamOrigin+path, RequestAuth{Key: token}, "ChatGPT-Account-ID", account, 1<<20)
	}
	if body, reason := get("/profiles/me"); reason == "" {
		if p := parseCodexProfile(body); p != nil {
			u.Profile = p
			progress.snapshot(r)
		}
	}
	date := time.UnixMilli(now).UTC()
	first := date.AddDate(0, 0, 1-max(date.Day(), 7))
	if body, reason := get("/usage/daily-token-usage-breakdown?start_date=" + first.Format(time.DateOnly)); reason == "" {
		if b := parseCodexBreakdown(body); b != nil {
			u.Breakdown = b
		}
	}
	if ctx.Err() != nil {
		return r.problem("failed", "network")
	}
	cache.At, cache.Usage = now, u
	r.Codex, r.Fetched, r.Status = u, &now, "ready"
	data, err := json.Marshal(cache)
	if err != nil || WritePrivateFile(path, data) != nil {
		return r.problem("failed", "cache")
	}
	return r
}

func (r UsageReport) CodexFailure() string {
	if r.Reason == nil {
		return ""
	}
	msg := map[string]string{"network": "couldn't reach ChatGPT", "refused": "ChatGPT refused this sign-in", "not_available": "usage isn't available for this plan", "rate_limited": "rate limited, try again shortly", "server": "ChatGPT error", "bad_response": "unexpected ChatGPT response", "cache": "couldn't save the usage cache"}
	return msg[*r.Reason]
}

func (u *CodexUsage) CreditLabel() string {
	credit := "-"
	if c := u.Credits; c != nil {
		switch {
		case c.Unlimited:
			credit = "unlimited"
		case c.Balance != nil:
			credit = SafeLine(*c.Balance)
		case c.Has:
			credit = "yes"
		default:
			credit = "none"
		}
	}
	return credit
}

func (r UsageReport) codexText() string {
	var b strings.Builder
	b.WriteString("Codex usage from ChatGPT")
	if r.Codex != nil && r.Codex.Profile != nil && r.Codex.Profile.Name != nil {
		fmt.Fprintf(&b, " for %s", SafeLine(*r.Codex.Profile.Name))
	}
	if r.Fetched != nil {
		fmt.Fprintf(&b, ", updated %s", localtime.Format(*r.Fetched, "15:04 MST"))
	}
	b.WriteByte('\n')
	if r.Reason != nil {
		fmt.Fprintf(&b, "Refresh failed: %s.\n", r.CodexFailure())
	}
	u := r.Codex
	if u == nil {
		return b.String()
	}
	date := time.Now().UTC()
	today := date.Unix() / 86400
	month := today - int64(date.Day()) + 1
	if u.Profile != nil {
		u.Profile.text(&b, today, month)
	}
	if u.Breakdown != nil {
		first := month
		switch r.Period {
		case "today":
			first = today
		case "7d":
			first = today - 6
		}
		u.Breakdown.text(&b, r.Period, first, today)
	}
	credit := u.CreditLabel()
	spend := "not reached"
	if u.SpendLimitReached {
		spend = "reached"
	}
	fmt.Fprintf(&b, "Plan          %s\nCredits       %s\nSpend limit   %s\n", SafeLine(u.Plan), credit, spend)
	has := false
	for _, l := range u.Limits {
		for _, w := range []*CodexWindow{l.Primary, l.Secondary} {
			if w == nil {
				continue
			}
			if !has {
				b.WriteString("\nLimits\n")
				has = true
			}
			fmt.Fprintf(&b, "- %s (%dh window): %.0f%% used", SafeLine(l.Name), w.Seconds/3600, w.Used)
			if w.Reset != nil {
				fmt.Fprintf(&b, ", resets %s", localtime.Format(*w.Reset, "15:04 MST"))
			}
			b.WriteByte('\n')
		}
	}
	if !has {
		b.WriteString("Limits        none on this plan\n")
	}
	return b.String()
}
