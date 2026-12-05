package gateway

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGatewayUsageReportsAndFinishedDayCache(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_HOME", root)
	t.Setenv("AI_GATEWAY_API_KEY", "account-fixture")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:9317")
	var ranges []string
	status := 200
	failFinished := false
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old }()
	http.DefaultTransport = transportFunc(func(r *http.Request) (*http.Response, error) {
		q := r.URL.Query()
		if r.URL.Path != "/v1/report" || r.Header.Get("Authorization") != "Bearer account-fixture" || q.Get("api_key_id") != "self" || q.Get("group_by") != "model" {
			return nil, fmt.Errorf("wrong request")
		}
		ranges = append(ranges, q.Get("start_date")+".."+q.Get("end_date"))
		rows := `{"model":"a","request_count":1,"input_tokens":4,"output_tokens":1,"total_cost":0.25}`
		if q.Get("start_date") == q.Get("end_date") {
			rows = `{"model":"a","request_count":2,"input_tokens":10,"output_tokens":5,"total_cost":0.5}`
		} else if q.Get("start_date") == "2026-10-01" {
			rows += `,{"model":"b","request_count":4,"input_tokens":40,"output_tokens":8,"total_cost":2}`
		}
		code := status
		if failFinished && q.Get("start_date") != q.Get("end_date") {
			code = 503
		}
		return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(`{"results":[` + rows + `]}`))}, nil
	})
	now := time.Date(2026, 10, 12, 5, 0, 0, 0, time.UTC)
	get := func(period string) UsageReport {
		return fetchUsageAt(context.Background(), period, "gateway", now, nil)
	}
	var snapshots []UsageReport
	month := fetchUsageAt(context.Background(), "month", "gateway", now, func(r UsageReport) {
		snapshots = append(snapshots, r)
	})
	if len(snapshots) < 2 {
		t.Fatal("missing partial reports")
	}
	first := snapshots[0]
	if first.Status != "fetching" || first.ForPeriod("today").Totals.Requests != 2 || first.HasPeriod("7d") || len(first.ForPeriod("month").Models) != 0 {
		t.Fatalf("unexpected first snapshot: %+v", first)
	}
	if !snapshots[1].HasPeriod("7d") || snapshots[1].HasPeriod("month") {
		t.Fatal("weekly snapshot changed after monthly fetch")
	}
	if month.Status != "ready" || month.Totals.Requests != 7 || month.Totals.Input != 54 || month.Totals.Output != 14 || month.Totals.Spend != 2.75 || len(month.Models) != 2 || month.Models[0].Model != "b" {
		t.Fatalf("%+v", month)
	}
	week := get("7d")
	if !strings.Contains(week.Text(), "- a  $0.7500  3 requests  20 tokens") {
		t.Fatal(week.Text())
	}
	want := "2026-10-12..2026-10-12 2026-10-06..2026-10-11 2026-10-01..2026-10-11 2026-10-12..2026-10-12"
	if strings.Join(ranges, " ") != want {
		t.Fatal(ranges)
	}
	status = 403
	failed := get("month")
	if failed.Status != "failed" || failed.Reason == nil || *failed.Reason != "refused" || failed.Totals != month.Totals {
		t.Fatal(failed)
	}
	now = now.AddDate(0, 0, 1)
	if r := get("today"); r.Totals.Requests != 0 || r.Fetched != nil {
		t.Fatal(r)
	}
	status = 200
	failFinished = true
	r := get("month")
	if r.Status != "failed" || r.Fetched != nil || r.Totals.Spend != 2.25 || r.ForPeriod("today").Totals.Spend != 0.5 || r.ForPeriod("7d").Totals.Spend != 0.25 {
		t.Fatal(r)
	}
	t.Setenv("AI_GATEWAY_API_KEY", "separate-key")
	now = now.AddDate(0, 0, -1)
	if r := get("month"); r.Totals.Requests != 0 {
		t.Fatal("previous account data visible")
	}
}
