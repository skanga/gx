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

// fx usage 1056, 2065 and 2125 exercise snapshots that never reached disk.
func TestDashboardRetainsOnlyEligibleCompletedRanges(t *testing.T) {
	day1 := time.Date(2026, 10, 11, 23, 59, 0, 0, time.UTC)
	day2 := day1.Add(time.Hour)
	report := func(now time.Time, today, week float64) UsageReport {
		d := &usageDays{Day: now.Format(time.DateOnly), At: now.UnixMilli(), Ranges: map[string][]ModelUsage{
			"today": {{Model: "live", Totals: UsageTotals{Spend: today}}},
		}}
		if week > 0 {
			d.Ranges["7d"] = []ModelUsage{{Model: "completed", Totals: UsageTotals{Spend: week}}}
		}
		return UsageReport{Period: "7d", Status: "fetching", days: d, account: [32]byte{1}}
	}
	first := report(day1, 0.5, 10)
	partial := report(day2, 0.5, 0)
	waiting := partial.DashboardSnapshot(first, day2)
	if waiting.HasPeriod("7d") || !waiting.HasRows("7d") || waiting.ForPeriod("7d").Totals.Spend != 10 || waiting.ForPeriod("today").Totals.Spend != 0.5 {
		t.Fatal("mixed live spend into yesterday's range", waiting)
	}
	second := report(day2, 0.5, 22.5)
	ready := second.DashboardSnapshot(waiting, day2)
	if !ready.HasPeriod("7d") || ready.Totals.Spend != 23 {
		t.Fatal(ready)
	}
	rolledBack := second.DashboardSnapshot(waiting, day1)
	if rolledBack.Totals.Spend != 10 || rolledBack.HasRows("today") {
		t.Fatal("future results survived rollback", rolledBack)
	}
	if second.DashboardSnapshot(ready, day1).HasRows("7d") {
		t.Fatal("future cache visible")
	}
	midnight := second.DashboardSnapshot(waiting, day2.AddDate(0, 0, 1))
	if midnight.Totals.Spend != 22.5 || midnight.HasRows("today") || midnight.HasPeriod("7d") {
		t.Fatal(midnight)
	}
	partial.account[0]++
	if partial.DashboardSnapshot(first, day2).HasRows("7d") {
		t.Fatal("another account's range visible")
	}
	if first.ForPeriod("7d").Totals.Spend != 10.5 || waiting.ForPeriod("7d").Totals.Spend != 10 {
		t.Fatal("earlier snapshots mutated")
	}
}

// fx tui-usage: another process can replace a saved token during a report.
func TestUsageRetriesRotatedTeamLogin(t *testing.T) {
	const issuer = "http://localhost:8764"
	t.Setenv("GX_TEST_OAUTH_ISSUER_URL", issuer)
	t.Setenv("GX_GATEWAY_BASE_URL", "http://localhost:8765")
	t.Setenv("AI_GATEWAY_API_KEY", "")
	t.Setenv("VERCEL_OIDC_TOKEN", "")
	original := http.DefaultTransport
	defer func() { http.DefaultTransport = original }()
	for _, tc := range []struct {
		name             string
		rejectedAt, want int
	}{
		{"rotated", 1, 5}, {"midway", 2, 6}, {"unchanged", 1, 1}, {"other team", 1, 1}, {"other login", 1, 1}, {"refused twice", 1, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("GX_HOME", t.TempDir())
			path, err := loginPath()
			if err != nil {
				t.Fatal(err)
			}
			login := deviceSession{ID: strings.Repeat("1", 32), Issuer: issuer, Client: "fixture", Access: "launch", TeamID: "team_one", TeamSlug: "project-team", Expires: time.Now().Add(time.Hour).Unix()}
			if err := writeLogin(path, login); err != nil {
				t.Fatal(err)
			}
			calls := 0
			http.DefaultTransport = transportFunc(func(req *http.Request) (*http.Response, error) {
				calls++
				token := "launch"
				if calls > tc.rejectedAt {
					token = "rotated"
				}
				if req.Header.Get("Authorization") != "Bearer "+token {
					t.Fatal("unexpected credential")
				}
				status, body := 200, `{"results":[{"model":"fixture","total_cost":1}]}`
				switch req.URL.Path {
				case "/v1/report":
					if req.Header.Get("x-vercel-ai-gateway-team") != "team_one" {
						t.Fatal("wrong team")
					}
					if calls == tc.rejectedAt || tc.name == "refused twice" {
						status, body = 401, "{}"
						login.Access = "rotated"
						switch tc.name {
						case "unchanged":
							login.Access = "launch"
						case "other team":
							login.TeamID = "team_two"
						case "other login":
							login.ID = strings.Repeat("2", 32)
						case "refused twice":
							if calls > 1 {
								login.Access = "third"
							}
						}
						if err := writeLogin(path, login); err != nil {
							t.Fatal(err)
						}
					}
				case "/ai-gateway/usage-report":
					if req.URL.Query().Get("teamId") != "team_one" {
						t.Fatal("wrong budget team")
					}
					body = `{"users":[]}`
				default:
					t.Fatalf("unexpected request %s", req.URL.Path)
				}
				return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			now := time.Date(2026, 10, 12, 5, 0, 0, 0, time.UTC)
			r := fetchUsageAt(context.Background(), "month", "gateway", now, nil)
			if calls != tc.want {
				t.Fatalf("got %d requests, want %d", calls, tc.want)
			}
			if tc.want > 2 {
				if r.Status != "ready" || r.Totals.Spend != 2 || r.Label != "project-team (gx login)" {
					t.Fatal(r)
				}
				r = fetchUsageAt(context.Background(), "month", "gateway", now, nil)
				if r.Status != "ready" || calls != tc.want+2 {
					t.Fatal("subsequent refresh did not reuse completed ranges")
				}
			} else if r.Reason == nil || *r.Reason != "refused" {
				t.Fatal(r)
			}
		})
	}
}
