package gateway

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gx/internal/filelock"
	"gx/internal/localtime"
)

type GrokProduct struct {
	Name string  `json:"name"`
	Used float64 `json:"used_percent"`
}
type GrokSettings struct {
	Plan     *string `json:"plan"`
	OnDemand *bool   `json:"on_demand_enabled"`
	URL      *string `json:"usage_url"`
}
type GrokUsage struct {
	Used     *float64      `json:"used_percent"`
	Period   *string       `json:"period"`
	Reset    *int64        `json:"resets_at_ms"`
	Products []GrokProduct `json:"products"`
	Prepaid  *int64        `json:"prepaid_cents"`
	Paid     *int64        `json:"on_demand_used_cents"`
	Cap      *int64        `json:"on_demand_cap_cents"`
	Settings *GrokSettings `json:"settings"`
}

type grokCents int64

func (c *grokCents) UnmarshalJSON(raw []byte) error {
	var amount struct{ Val json.RawMessage }
	if err := json.Unmarshal(raw, &amount); err != nil {
		return err
	}
	var n float64
	var err error
	if len(amount.Val) > 0 && string(amount.Val) != "null" {
		if amount.Val[0] == '"' {
			var s string
			if err := json.Unmarshal(amount.Val, &s); err != nil {
				return err
			}
			v, e := strconv.ParseInt(s, 10, 64)
			n, err = float64(v), e
		} else {
			err = json.Unmarshal(amount.Val, &n)
		}
	}
	if err != nil || math.Abs(n) > 1e11 {
		return errUsageResponse
	}
	*c = grokCents(math.Abs(n))
	return nil
}

func parseGrokBilling(raw []byte) (*GrokUsage, error) {
	var root *struct {
		Config *struct {
			CreditUsagePercent                                            *float64
			CurrentPeriod                                                 *struct{ Type, End string }
			BillingPeriodEnd                                              string
			MonthlyLimit, Used, PrepaidBalance, OnDemandUsed, OnDemandCap *grokCents
			ProductUsage                                                  []*struct {
				Product      json.RawMessage
				UsagePercent float64
			}
		}
	}
	if json.Unmarshal(raw, &root) != nil || root == nil {
		return nil, errUsageResponse
	}
	u := &GrokUsage{Products: []GrokProduct{}}
	c := root.Config
	if c == nil {
		return u, nil
	}
	u.Used = c.CreditUsagePercent
	if u.Used != nil && (*u.Used < 0 || *u.Used > 10000) {
		return nil, errUsageResponse
	}
	period := ""
	end := c.BillingPeriodEnd
	if p := c.CurrentPeriod; p != nil {
		switch {
		case strings.HasSuffix(p.Type, "_WEEKLY"):
			period = "weekly"
		case strings.HasSuffix(p.Type, "_MONTHLY"):
			period = "monthly"
		}
		if _, err := time.Parse(time.RFC3339Nano, p.End); err == nil {
			end = p.End
		}
	}
	if u.Used == nil && c.MonthlyLimit != nil && *c.MonthlyLimit > 0 {
		var used float64
		if c.Used != nil {
			used = float64(*c.Used)
		}
		v := min(10000, used*100/float64(*c.MonthlyLimit))
		u.Used = &v
		if period == "" {
			period = "monthly"
		}
	}
	if period != "" {
		u.Period = &period
		if u.Used == nil {
			u.Used = new(float64)
		}
	}
	if t, err := time.Parse(time.RFC3339Nano, end); err == nil {
		ms := t.UnixMilli()
		u.Reset = &ms
	}
	for _, p := range c.ProductUsage {
		if p == nil {
			return nil, errUsageResponse
		}
		if p.Product == nil {
			continue
		}
		var product *string
		if json.Unmarshal(p.Product, &product) != nil || product == nil {
			return nil, errUsageResponse
		}
		name := strings.TrimPrefix(*product, "PRODUCT_")
		if name == "" || name == "UNSPECIFIED" || len(name) > 64 {
			continue
		}
		if p.UsagePercent < 0 || p.UsagePercent > 10000 {
			return nil, errUsageResponse
		}
		u.Products = append(u.Products, GrokProduct{strings.ToLower(strings.ReplaceAll(name, "_", " ")), p.UsagePercent})
		if len(u.Products) == 16 {
			break
		}
	}
	u.Prepaid, u.Paid, u.Cap = (*int64)(c.PrepaidBalance), (*int64)(c.OnDemandUsed), (*int64)(c.OnDemandCap)
	return u, nil
}

func parseGrokSettings(raw []byte) *GrokSettings {
	var v *struct {
		Name     string `json:"subscription_tier_display"`
		Tier     string `json:"subscription_tier"`
		OnDemand *bool  `json:"on_demand_enabled"`
		URL      string `json:"usage_billing_redirect_url"`
	}
	if json.Unmarshal(raw, &v) != nil || v == nil {
		return nil
	}
	s := &GrokSettings{OnDemand: v.OnDemand}
	for _, name := range []string{v.Name, v.Tier} {
		if len(name) > 0 && len(name) <= 64 {
			s.Plan = &name
			break
		}
	}
	if len(v.URL) <= 512 && strings.HasPrefix(v.URL, "https://") {
		s.URL = &v.URL
	}
	return s
}

func FetchGrokUsage(ctx context.Context, storage, period string, progress UsageProgress) UsageReport {
	r := UsageReport{Kind: "usage", Schema: 2, Source: "ai_gateway", Period: period, Models: []ModelUsage{}}
	path := filepath.Join(storage, "grok-auth.json")
	login, err := currentGrokSession(ctx, path)
	now := time.Now().UnixMilli()
	if err != nil {
		return r.problem("unavailable", "no_gateway_sign_in")
	}
	r.Source = "grok"
	id := sha256.Sum256([]byte("grok\x00" + login.Account))
	cachePath := filepath.Join(storage, "usage-cache", fmt.Sprintf("%x.json", id))
	lock, err := filelock.ForPath(ctx, cachePath)
	if err != nil {
		return r.problem("failed", "cache")
	}
	defer lock.Close()
	var cache struct {
		At    int64
		Usage *GrokUsage
	}
	if data, err := ReadPrivateFile(cachePath, 512<<10); err == nil && json.Unmarshal(data, &cache) == nil && cache.At > 0 && cache.Usage != nil {
		at := cache.At
		r.Grok, r.Fetched = cache.Usage, &at
	}
	progress.snapshot(r)
	get := func(path string) ([]byte, string) {
		return accountUsageGet(ctx, "https://cli-chat-proxy.grok.com/v1"+path, RequestAuth{Key: login.Token}, "x-userid", login.Account, 256<<10)
	}
	body, reason := get("/billing?format=credits")
	if reason == "refused" && ctx.Err() == nil {
		newer, err := readGrokSession(path)
		if err == nil && newer.Account == login.Account && newer.Token != login.Token {
			login = newer
			body, reason = get("/billing?format=credits")
		}
	}
	if reason != "" {
		return r.problem("failed", reason)
	}
	u, err := parseGrokBilling(body)
	if err != nil {
		return r.problem("failed", "bad_response")
	}
	if r.Grok != nil {
		u.Settings = r.Grok.Settings
	}
	r.Grok = u
	r.Fetched = &now
	if progress != nil {
		snapshot := *u
		partial := r
		partial.Grok = &snapshot
		progress.snapshot(partial)
	}
	if body, reason = get("/settings"); reason == "" {
		if settings := parseGrokSettings(body); settings != nil {
			u.Settings = settings
		}
	}
	if ctx.Err() != nil {
		return r.problem("failed", "network")
	}
	cache.At, cache.Usage = now, u
	data, err := json.Marshal(cache)
	if err != nil || WritePrivateFile(cachePath, data) != nil {
		return r.problem("failed", "cache")
	}
	r.Status = "ready"
	return r
}

// GrokFailure returns the provider-specific reason for a failed refresh.
func (r UsageReport) GrokFailure() string {
	if r.Reason == nil {
		return ""
	}
	msg := map[string]string{"network": "couldn't reach Grok", "refused": "Grok refused this sign-in", "not_available": "usage isn't available for this plan", "rate_limited": "rate limited, try again shortly", "server": "Grok error", "bad_response": "unexpected Grok response", "cache": "couldn't save the usage cache"}
	return msg[*r.Reason]
}

func (r UsageReport) grokText() string {
	var b strings.Builder
	b.WriteString("Grok usage from xAI")
	if r.Fetched != nil {
		fmt.Fprintf(&b, ", updated %s", localtime.Format(*r.Fetched, "15:04 MST"))
	}
	b.WriteByte('\n')
	if r.Reason != nil {
		fmt.Fprintf(&b, "Refresh failed: %s.\n", r.GrokFailure())
	}
	u := r.Grok
	if u == nil {
		return b.String()
	}
	plan := "-"
	if u.Settings != nil && u.Settings.Plan != nil {
		plan = SafeLine(*u.Settings.Plan)
	}
	fmt.Fprintf(&b, "Plan          %s\n", plan)
	if u.Settings != nil && u.Settings.URL != nil {
		fmt.Fprintf(&b, "Usage page    %s (managed by your team)\n", SafeLine(*u.Settings.URL))
	}
	if u.Used == nil && len(u.Products) == 0 && u.Prepaid == nil && u.Cap == nil && u.Paid == nil {
		b.WriteString("Billing       none reported for this plan\n")
		return b.String()
	}
	if u.Used != nil {
		period := "plan's"
		if u.Period != nil {
			period = *u.Period
		}
		fmt.Fprintf(&b, "Used          %.0f%% of the %s allowance", math.Floor(*u.Used), period)
		if u.Reset != nil {
			fmt.Fprintf(&b, ", resets %s", localtime.Format(*u.Reset, "Jan 2, 2006 15:04 MST"))
		}
		b.WriteByte('\n')
	}
	for i, p := range u.Products {
		if i == 0 {
			b.WriteString("By product    ")
		} else {
			b.WriteString(", ")
		}
		fmt.Fprintf(&b, "%s %.1f%%", SafeLine(p.Name), p.Used)
	}
	if len(u.Products) > 0 {
		b.WriteByte('\n')
	}
	credits := "-"
	if u.Prepaid != nil {
		credits = fmt.Sprintf("$%.2f", float64(*u.Prepaid)/100)
		if *u.Prepaid == 0 {
			credits = "none"
		}
	}
	fmt.Fprintf(&b, "Credits       %s\nPay as you go ", credits)
	if u.Cap == nil || *u.Cap == 0 || u.Settings != nil && u.Settings.OnDemand != nil && !*u.Settings.OnDemand {
		b.WriteString("off\n")
	} else {
		var paid int64
		if u.Paid != nil {
			paid = *u.Paid
		}
		fmt.Fprintf(&b, "$%.2f of $%.2f this month\n", float64(paid)/100, float64(*u.Cap)/100)
	}
	return b.String()
}
