package gateway

import (
	"context"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoginTeamSelection(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_HOME", root)
	previous := http.DefaultTransport
	defer func() { http.DefaultTransport = previous }()
	var body string
	http.DefaultTransport = transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() != "https://api.vercel.com/v2/teams" || r.Header.Get("Authorization") != "Bearer old-key" {
			t.Fatal("unexpected team listing request")
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	s := deviceSession{Issuer: vercelIssuer, Client: "fixture", Access: "old-key", Expires: 123}
	ctx := context.Background()
	body = `{"teams":[]}`
	if err := s.selectTeam(ctx, nil); err != nil || s.TeamID != "" {
		t.Fatal(s.TeamID, err)
	}
	body = `{"teams":[{"id":"bad&scope","slug":"bad"},{"id":"second","slug":"two"}]}`
	if err := s.selectTeam(ctx, nil); err != nil || s.TeamID != "second" {
		t.Fatal(s.TeamID, err)
	}
	if err := saveDeviceLogin(ctx, s); err != nil {
		t.Fatal(err)
	}
	body = `{"teams":[{"id":"first","slug":"one","name":"unsafe\u001b[2J"},{"id":"second","slug":"two"}]}`
	if err := s.selectTeam(ctx, func(_ context.Context, teams []LoginTeam, selected int) (int, error) {
		if selected != 1 || teams[0].Name != "one" || teams[0].Current || !teams[1].Current {
			t.Fatal("saved selection or display name", selected, teams)
		}
		return 0, context.Canceled
	}); err != context.Canceled || s.TeamID != "second" {
		t.Fatal("cancelled selection modified session", err)
	}
	body = `{"unrelated":[]}`
	if err := s.selectTeam(ctx, nil); err == nil {
		t.Fatal("malformed team list accepted")
	}
}
