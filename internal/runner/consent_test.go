package runner

import (
	"context"
	"encoding/json"
	"errors"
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

func TestConsentScopeAndConcurrentWrites(t *testing.T) {
	storage, root := t.TempDir(), t.TempDir()
	dir := filepath.Join(storage, "sandbox")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	config := filepath.Join(dir, "config.json")
	write := func(raw string) {
		t.Helper()
		if err := os.WriteFile(config, []byte(raw), 0600); err != nil {
			t.Fatal(err)
		}
	}
	write(`{"env":["CI"]}`)
	cfg, err := ReadConfig(storage)
	if err != nil {
		t.Fatal(err)
	}
	d := Destination{"vercel", "team_1", "team", "prj_1", "editor", "usr_1", "2026-12-08T12:00:00Z"}
	const writers = 8
	start := make(chan struct{})
	ch := make(chan error, writers)
	for range writers {
		go func() {
			<-start
			ch <- cfg.saveConsent(context.Background(), storage, root, nil, d)
		}()
	}
	close(start)
	for range writers {
		if err := <-ch; err != nil {
			t.Error(err)
		}
	}
	if t.Failed() {
		t.FailNow()
	}
	if !hasConsent(storage, root, d) || hasConsent(storage, t.TempDir(), d) {
		t.Fatal("repository scope")
	}
	for _, field := range []string{"account", "team", "project"} {
		other := d
		switch field {
		case "account":
			other.UserID += "x"
		case "team":
			other.TeamID += "x"
		case "project":
			other.ProjectID += "x"
		}
		if hasConsent(storage, root, other) {
			t.Error(field)
		}
		if err := cfg.saveConsent(context.Background(), storage, root, nil, other); !errors.Is(err, errChanged) {
			t.Fatalf("concurrent %s overwrite: %v", field, err)
		}
	}
	write(`{"env":["HOME"]}`)
	if err := cfg.saveConsent(context.Background(), storage, root, &d, d); !errors.Is(err, errChanged) {
		t.Fatal("changed config overwritten", err)
	}
	key, err := consentKey(root, d.UserID)
	if err != nil {
		t.Fatal(err)
	}
	rec := filepath.Join(dir, "state", key, "consent.json")
	for _, bad := range []string{
		`{"Version":1,"team_id":"team_1","project_id":"prj_1","confirmed_at":"ok"}`,
		`{"version":1,"team_id":"team_1","team_id":"team_1","project_id":"prj_1","confirmed_at":"ok"}`,
		`{"version":1,"team_id":"team_1","project_id":"prj_1","confirmed_at":null}`,
	} {
		if err := os.WriteFile(rec, []byte(bad), 0600); err != nil {
			t.Fatal(err)
		}
		if hasConsent(storage, root, d) {
			t.Fatal("accepted malformed record", bad)
		}
	}
}

func TestCreateMissingDefaultProjectAfterConsent(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(fmt.Sprint(conflict), func(t *testing.T) {
			storage, root := t.TempDir(), t.TempDir()
			original := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = original })
			t.Setenv("GX_TEST_VERCEL_API_URL", "http://127.0.0.1:4567")
			accepted := false
			var methods []string
			http.DefaultTransport = fixtureTransport(func(r *http.Request) (*http.Response, error) {
				path := r.URL.RequestURI()
				methods = append(methods, r.Method+" "+path)
				code := 200
				var body string
				switch path {
				case "/v2/user":
					body = `{"user":{"id":"user","defaultTeamId":"team"}}`
				case "/v2/teams/team":
					body = `{"id":"team","slug":"demo","name":"Demo"}`
				case "/v9/projects/fx-sandbox?teamId=team":
					if accepted {
						body = `{"id":"prj","name":"fx-sandbox"}`
					} else {
						code = 404
					}
				case "/v11/projects?teamId=team":
					if !accepted || r.Method != "POST" {
						t.Fatal("created project before consent")
					}
					b, err := io.ReadAll(r.Body)
					if err != nil || string(b) != `{"name":"fx-sandbox"}` {
						t.Fatal("bad project creation request")
					}
					if conflict {
						code = 409
					} else {
						body = `{"id":"prj","name":"fx-sandbox"}`
					}
				default:
					t.Fatalf("unexpected %s", path)
				}
				return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			setup := Setup{Confirm: func(context.Context, string, mcp.Form) (mcp.FormAnswer, error) {
				accepted = true
				return mcp.FormAnswer{Action: "accept", Content: map[string]json.RawMessage{"copy": json.RawMessage(`"Yes"`)}}, nil
			}}
			login := vercelLogin{token: "test"}
			cfg, err := ReadConfig(storage)
			if !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			if _, err = setup.discover(context.Background(), storage, root, login, cfg); err != nil {
				t.Fatal(err)
			}
			want := []string{"GET /v2/user", "GET /v2/teams/team", "GET /v9/projects/fx-sandbox?teamId=team", "POST /v11/projects?teamId=team"}
			if conflict {
				want = append(want, "GET /v9/projects/fx-sandbox?teamId=team")
			}
			if !slices.Equal(want, methods) {
				t.Fatal(methods)
			}
			headless := Setup{Child: true}
			if _, err = headless.discover(context.Background(), storage, root, login, cfg); err != nil {
				t.Fatal("same process", err)
			}
			fresh, err := ReadConfig(storage)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = headless.discover(context.Background(), storage, root, login, fresh); err != nil {
				t.Fatal("reopened", err)
			}
			if _, err = headless.discover(context.Background(), storage, t.TempDir(), login, fresh); err != errChild {
				t.Fatal("other repository", err)
			}
		})
	}
}
