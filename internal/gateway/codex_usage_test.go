package gateway

import (
	"encoding/json"
	"testing"
)

func TestCodexRateLimitWindows(t *testing.T) {
	now := int64(123000)
	body := []byte(`{"plan_type":"pro","rate_limit":{"primary_window":{"used_percent":42,"limit_window_seconds":18000,"reset_at":168,"reset_after_seconds":99},"secondary_window":{"used_percent":9,"limit_window_seconds":604800,"reset_after_seconds":3600}},"additional_rate_limits":[{"limit_name":"expanded","rate_limit":{"limit_reached":true}}],"credits":{"has_credits":true,"balance":12.5},"spend_control":{"reached":true}}`)
	u, err := parseCodexUsage(body, now)
	if err != nil || len(u.Limits) != 2 || *u.Limits[0].Primary.Reset != 168000 || *u.Limits[0].Secondary.Reset != now+3600000 || !u.Limits[1].Reached || !u.SpendLimitReached || *u.Credits.Balance != "12.5" {
		t.Fatal(u, err)
	}
	for _, invalid := range []string{`{}`, `{"plan_type":"pro","rate_limit":{"primary_window":{"used_percent":42}}}`, `{"plan_type":"pro","credits":{"balance":-1}}`} {
		if _, err := parseCodexUsage([]byte(invalid), now); err == nil {
			t.Fatal(invalid)
		}
	}
}

func TestCodexProfileBucketsAndBreakdown(t *testing.T) {
	type bucket struct {
		Date   string `json:"start_date"`
		Tokens int    `json:"tokens"`
	}
	dates := []bucket{{"2026-11-02", 20}, {"2026-11-01", 10}}
	body, _ := json.Marshal(map[string]any{"stats": map[string]any{"daily_usage_buckets": dates}, "metadata": map[string]string{"stats_as_of": "2026-11-02"}})
	p := parseCodexProfile(body)
	if p == nil {
		t.Fatal("missing profile")
	}
	day := *dayNumber("2026-11-02")
	if p.tokens(day-1, day) != "30" || p.tokens(day+1, day+1) != "-" || p.Days[0].Tokens != 10 {
		t.Fatal(p)
	}
	if parseCodexBreakdown([]byte(`{"data":[{"date":"2026-11-01","models":[{"model":"x","credits":-1}]}]}`)) != nil {
		t.Fatal("negative usage accepted")
	}
}

func TestCodexProfileNumericCounts(t *testing.T) {
	p := parseCodexProfile([]byte(`{"stats":{"lifetime_tokens":2.5e3,"total_threads":null,"daily_usage_buckets":[{"start_date":"2026-01-01","tokens":3.9}]}}`))
	if p == nil || p.Lifetime == nil || *p.Lifetime != 2500 || p.Chats != nil || len(p.Days) != 1 || p.Days[0].Tokens != 3 {
		t.Fatal(p)
	}
	for _, v := range []string{"-0.1", "1e18", "1e400", `"123"`} {
		if parseCodexProfile([]byte(`{"stats":{"total_threads":`+v+`}}`)) != nil {
			t.Error(v)
		}
	}
}
