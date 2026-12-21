package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestSandboxWorkspaceGenerations(t *testing.T) {
	dir, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	root := filepath.Join(t.TempDir(), "repo 'with' spaces; $name")
	target := sandboxPath(root)
	client := persistentSandbox{login: vercelLogin{token: "private-test"}, dir: dir, project: "project", team: "test"}
	t.Setenv("GX_TEST_VERCEL_API_URL", "http://127.0.0.1:12345")
	original := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = original })
	var marker string
	var calls []string
	http.DefaultTransport = fixtureTransport(func(r *http.Request) (*http.Response, error) {
		if r.Method != "POST" || r.Header.Get("Authorization") != "Bearer fx-test-token" {
			t.Fatal("unexpected sandbox request")
		}
		var response string
		switch r.URL.RequestURI() {
		case "/v3/sandboxes?teamId=test":
			calls = append(calls, "create")
			response = fmt.Sprintf(`{"sandbox":{"vcpus":2,"expiresAt":%d},"session":{"id":"s1"}}`, time.Now().Add(time.Hour).UnixMilli())
		case "/v2/sandboxes/sessions/s1/cmd?teamId=test":
			var cmd struct {
				Command          string
				Args             []string
				Sudo, Wait, Logs bool
				Env              map[string]string
			}
			if err := json.NewDecoder(r.Body).Decode(&cmd); err != nil {
				t.Fatal(err)
			}
			if !cmd.Logs || !cmd.Wait || cmd.Env == nil || len(cmd.Env) != 0 {
				t.Fatal("invalid setup command flags")
			}
			var stdout string
			switch cmd.Command {
			case "id":
				if cmd.Sudo || !reflect.DeepEqual(cmd.Args, []string{"-un"}) {
					t.Fatal(cmd)
				}
				calls = append(calls, "user")
				stdout = "sandbox-user\n"
			case "bash":
				if len(cmd.Args) < 5 || cmd.Args[0] != "-c" || cmd.Args[3] != target || strings.Contains(cmd.Args[1], target) {
					t.Fatal(cmd)
				}
				if cmd.Sudo {
					if cmd.Args[4] != "sandbox-user" || !strings.Contains(cmd.Args[1], "chown") {
						t.Fatal(cmd)
					}
					calls = append(calls, "mkdir")
				} else {
					if !strings.Contains(cmd.Args[1], "git init") || !lowerHex(cmd.Args[4], 32) {
						t.Fatal(cmd)
					}
					marker = cmd.Args[4]
					calls = append(calls, "generation")
				}
			case "cat":
				if cmd.Sudo || !reflect.DeepEqual(cmd.Args, []string{target + "/.git/fx-generation"}) {
					t.Fatal(cmd)
				}
				calls = append(calls, "marker")
				stdout = marker + "\n"
			default:
				t.Fatal(cmd)
			}
			out, _ := json.Marshal(map[string]string{"stream": "stdout", "data": stdout})
			response = string(out) + "\n" + `{"command":{"exitCode":0}}` + "\n"
		default:
			t.Fatal(r.URL)
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(response))}, nil
	})
	var report syncReport
	run := func(want ...string) string {
		t.Helper()
		calls = nil
		report = syncReport{}
		old := marker
		_, err := client.withWorkspace(context.Background(), root, &report, func(s sandboxSession, gen string) error {
			calls = append(calls, "push")
			if gen != marker || gen == "" || s.ID != "s1" {
				t.Fatal(gen, s)
			}
			saved, err := client.manifestGeneration(&report)
			if err != nil || saved != gen {
				t.Fatal("manifest not ready", saved, err)
			}
			return nil
		})
		if err != nil || !reflect.DeepEqual(calls, want) {
			t.Fatalf("calls %v, want %v; err %v", calls, want, err)
		}
		return old
	}
	run("create", "user", "mkdir", "generation", "marker", "push")
	pending := filepath.Join(dir.Name(), "pending")
	if err := os.Mkdir(pending, 0700); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(pending, "record")
	if err := os.WriteFile(record, []byte("pending"), 0600); err != nil {
		t.Fatal(err)
	}
	run("marker", "push")
	if _, err := os.Stat(record); err != nil {
		t.Fatal("lost pending data for matching marker")
	}
	marker = "a-different-generation"
	if old := run("marker", "generation", "push"); old == marker {
		t.Fatal("marker reused")
	}
	if report.PendingCleared != 1 || report.ManifestReset {
		t.Fatal(report)
	}
	if _, err := os.Lstat(pending); !os.IsNotExist(err) {
		t.Fatal("old pending directory retained")
	}
	b, _ := json.Marshal(map[string]any{"generation": marker, "files": map[string]any{"a": map[string]any{"size": 1}}})
	if err := replaceRecord(dir, "manifest.json", b); err != nil {
		t.Fatal(err)
	}
	run("marker", "generation", "push")
	if !report.ManifestReset || report.PendingCleared != 0 {
		t.Fatal(report)
	}
}

func TestSandboxSetupOutput(t *testing.T) {
	for _, tc := range []struct {
		body, want string
		exit       int64
		ok         bool
	}{
		{"{\"stream\":\"stdout\",\"data\":\"ab\"}\n{\"command\":{\"exitCode\":null}}\n{\"stream\":\"stderr\",\"data\":\"warning\"}\n{\"command\":{\"exitCode\":4}}", "ab", 4, true},
		{`{"stream":"stdout","data":"a"}`, "", 0, false},
		{`{"command":{}}`, "", 0, false},
		{`{"command":{"exitCode":"0"}}`, "", 0, false},
		{`{"stream":"stdout","data":null}`, "", 0, false},
		{`{"stream":"stdout","data":"` + strings.Repeat("a", 4097) + `"}`, "", 0, false},
	} {
		text, code, err := setupOutput(strings.NewReader(tc.body))
		if (err == nil) != tc.ok || text != tc.want || code != tc.exit {
			t.Fatal(len(tc.body), code, err)
		}
	}
}

func TestPrepareWorkspaceRecoversEndedSessionOnce(t *testing.T) {
	for _, keepFailing := range []bool{false, true} {
		t.Run(fmt.Sprint(keepFailing), func(t *testing.T) {
			dir, err := os.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			defer dir.Close()
			client := persistentSandbox{dir: dir, team: "t", project: "p"}
			end := time.Now().Add(time.Hour).UnixMilli()
			name := "fx-" + filepath.Base(dir.Name())
			if err := client.saveSession(sandboxSession{Name: name, ID: "old", Expires: &end, VCPUs: 2}); err != nil {
				t.Fatal(err)
			}
			if err := replaceRecord(dir, "manifest.json", []byte(`{"generation":"seen"}`)); err != nil {
				t.Fatal(err)
			}
			t.Setenv("GX_TEST_VERCEL_API_URL", "http://127.0.0.1:1234")
			old := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = old })
			var calls []string
			http.DefaultTransport = fixtureTransport(func(r *http.Request) (*http.Response, error) {
				calls = append(calls, r.Method+" "+r.URL.Path)
				code := 200
				body := ""
				switch r.URL.Path {
				case "/v2/sandboxes/sessions/old/cmd":
					code = 410
				case "/v2/sandboxes/" + name:
					body = fmt.Sprintf(`{"sandbox":{"vcpus":2,"expiresAt":%d},"session":{"id":"new"}}`, end)
				case "/v2/sandboxes/sessions/new/cmd":
					if keepFailing {
						code = 404
					} else {
						body = "{\"stream\":\"stdout\",\"data\":\"seen\"}\n{\"command\":{\"exitCode\":0}}\n"
					}
				default:
					t.Fatal(r.URL)
				}
				return &http.Response{StatusCode: code, Body: io.NopCloser(strings.NewReader(body))}, nil
			})
			sent := false
			session, err := client.withWorkspace(context.Background(), dir.Name(), &syncReport{}, func(state sandboxSession, generation string) error {
				if state.ID != "new" || generation != "seen" {
					t.Fatal(state, generation)
				}
				sent = true
				return nil
			})
			want := []string{"POST /v2/sandboxes/sessions/old/cmd", "GET /v2/sandboxes/" + name, "POST /v2/sandboxes/sessions/new/cmd"}
			if !reflect.DeepEqual(want, calls) || sent == keepFailing || (err != nil) != keepFailing || sent && session.ID != "new" {
				t.Fatal(session, calls, sent, err)
			}
		})
	}
}
