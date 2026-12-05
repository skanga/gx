package gateway

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
)

func TestTeamReadinessLimitsAndDefaults(t *testing.T) {
	previous := http.DefaultTransport
	defer func() { http.DefaultTransport = previous }()
	var calls [20]atomic.Int32
	http.DefaultTransport = transportFunc(func(r *http.Request) (*http.Response, error) {
		index, err := strconv.Atoi(r.URL.Query().Get("teamId"))
		if err != nil || index < 0 || index >= len(calls) {
			return nil, fmt.Errorf("bad team")
		}
		n := calls[index].Add(1)
		status := 200
		body := `{"data":[{"id":"fixture"}]}`
		switch index {
		case 0:
			status = 401
		case 1:
			status = 403
		case 2:
			body = `{"data":[]}`
		case 3:
			status = 503
		case 4:
			if n == 1 {
				status = 429
			}
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	p := TeamSelection{Teams: make([]LoginTeam, len(calls))}
	for i := range p.Teams {
		p.Teams[i].ID = strconv.Itoa(i)
	}
	p.Teams[5].Limited = true
	p.Teams[5].SAML.Enforced = true
	p.checkTeams(context.Background(), "fixture")
	for i := range calls {
		tally := &calls[i]
		want := int32(1)
		switch {
		case i == 5 || i >= 17:
			want = 0
		case i == 3 || i == 4:
			want = 2
		}
		if tally.Load() != want {
			t.Errorf("team %d requests = %d, want %d", i, tally.Load(), want)
		}
	}
	for i, want := range []string{"no access (HTTP 401)", "no access", "no models", "AI Gateway busy", "", "needs SSO sign-in"} {
		if got := p.Teams[i].AccessLabel(); got != want {
			t.Errorf("team %d label %q, want %q", i, got, want)
		}
	}
	if defaultTeam(p.Teams, 0) != 3 || defaultTeam(p.Teams, 4) != 4 {
		t.Fatal("unexpected default")
	}
	check := p.Teams[3].check
	if _, _, err := check.pickModel(p.Teams[3], "saved", false); err == nil {
		t.Fatal("changed providers without a catalog")
	}
	if model, warning, err := check.pickModel(p.Teams[3], "saved", true); model != "saved" || warning == "" || err != nil {
		t.Fatal(model, warning, err)
	}
}
