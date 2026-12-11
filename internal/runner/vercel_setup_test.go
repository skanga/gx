package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gx/internal/mcp"
)

type fixtureTransport func(*http.Request) (*http.Response, error)

func (f fixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestDestinationDiscovery(t *testing.T) {
	for _, tc := range []struct{ name, setting, cli, want string }{
		{"account", "", "", "default"}, {"cli", "", "from-cli", "from-cli"}, {"setting", "selected", "from-cli", "selected"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			storage := t.TempDir()
			login := vercelLogin{token: "private-value", dir: t.TempDir()}
			if tc.cli != "" {
				if err := os.WriteFile(filepath.Join(login.dir, "config.json"), []byte(fmt.Sprintf(`{"currentTeam":%q}`, tc.cli)), 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc.setting != "" {
				if err := os.WriteFile(filepath.Join(storage, "settings.json"), []byte(fmt.Sprintf(`{"sandbox_team":%q}`, tc.setting)), 0600); err != nil {
					t.Fatal(err)
				}
			}
			t.Setenv("GX_TEST_VERCEL_API_URL", "http://[::1]:12345")
			original := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = original })
			var paths []string
			http.DefaultTransport = fixtureTransport(func(r *http.Request) (*http.Response, error) {
				if r.Header.Get("Authorization") != "Bearer fx-test-token" || r.URL.Host != "[::1]:12345" || r.Method != "GET" {
					t.Fatal("unexpected request destination, method or bearer")
				}
				path := r.URL.RequestURI()
				paths = append(paths, path)
				var body string
				switch path {
				case "/v2/user":
					body = `{"user":{"id":"usr","defaultTeamId":"default"}}`
				case "/v2/teams/" + tc.want:
					body = `{"id":"team","slug":"chosen","name":"Chosen Team"}`
				case "/v9/projects/fx-sandbox?teamId=team":
					body = `{"id":"project","name":"fx-sandbox"}`
				default:
					t.Fatalf("unexpected path %s", path)
				}
				return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			setup := Setup{Confirm: func(ctx context.Context, server string, f mcp.Form) (mcp.FormAnswer, error) {
				if !strings.Contains(f.Message, "Chosen Team, project fx-sandbox?") {
					t.Fatal(f.Message)
				}
				return mcp.FormAnswer{Action: "accept", Content: map[string]json.RawMessage{"copy": json.RawMessage(`"No"`)}}, nil
			}}
			for range 2 {
				if _, err := setup.discover(context.Background(), storage, storage, login, Config{}); err != errDeclined {
					t.Fatal(err)
				}
			}
			want := []string{"/v2/user", "/v2/teams/" + tc.want, "/v9/projects/fx-sandbox?teamId=team"}
			if !slices.Equal(paths, want) {
				t.Fatal(paths)
			}
		})
	}
}

func TestDestinationGuards(t *testing.T) {
	t.Setenv("GX_TEST_VERCEL_API_URL", "https://invalid.example")
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	calls := 0
	http.DefaultTransport = fixtureTransport(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.URL.String() != "https://api.vercel.com/v2/user" || r.Header.Get("Authorization") != "Bearer test" {
			t.Fatal("invalid override redirected credentials")
		}
		return &http.Response{StatusCode: 403, Body: io.NopCloser(strings.NewReader("private server message"))}, nil
	})
	login := vercelLogin{token: "test"}
	for _, tc := range []struct {
		s    *Setup
		want error
	}{{nil, errHeadless}, {&Setup{Child: true}, errChild}} {
		if _, got := tc.s.discover(context.Background(), t.TempDir(), t.TempDir(), login, Config{}); got != tc.want {
			t.Fatal(got)
		}
	}
	if calls != 0 {
		t.Fatal("setup contacted Vercel without a form channel")
	}
	if _, err := new(Setup).discover(context.Background(), t.TempDir(), t.TempDir(), login, Config{Remote: &Destination{}}); err != errExpiredLogin || calls != 1 {
		t.Fatal("saved destination was not checked against the login")
	}
}
