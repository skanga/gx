package runner

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestPersistentSandboxEstablish(t *testing.T) {
	const created = `{"sandbox":{"vcpus":4},"session":{"id":"s1","startedAt":1000,"timeout":2700000}}`
	const resumed = `{"sandbox":{"vcpus":2,"expiresAt":4000000},"session":{"id":"s2"}}`
	const taken = `{"error":{"message":"name already taken"}}`
	const size = `{"error":{"message":"resources.vcpus are not available"}}`
	const missing = `{"error":{"message":"sandbox missing"}}`
	type exchange struct {
		method string
		status int
		reply  string
	}
	post := exchange{"POST", 201, created}
	get := exchange{"GET", 200, resumed}
	conflict := exchange{"POST", 409, taken}
	badName := exchange{"POST", 400, taken}
	gone := exchange{"GET", 404, missing}
	for _, tc := range []struct {
		name, cache string
		steps       []exchange
		want        string
		created     bool
		fail        int
	}{
		{"create", "", []exchange{post}, "s1", true, 0},
		{"conflict", "", []exchange{conflict, get}, "s2", false, 0},
		{"taken", "", []exchange{badName, get}, "s2", false, 0},
		{"taken then missing", "", []exchange{badName, gone}, "", false, 400},
		{"conflict then deleted", "", []exchange{conflict, gone, post}, "s1", true, 0},
		{"size refused", "", []exchange{{"POST", 400, size}}, "", false, 400},
		{"current", "live", nil, "cached", false, 0},
		{"expired", "expired", []exchange{get}, "s2", false, 0},
		{"deleted", "expired", []exchange{gone, post}, "s1", true, 0},
		{"malformed cache", "bad", []exchange{post}, "s1", true, 0},
		{"unauthorized", "", []exchange{{"POST", 403, missing}}, "", false, 403},
		{"invalid response", "", []exchange{{"POST", 200, `{"sandbox":{"vcpus":2},"session":{"id":"..","startedAt":1,"timeout":1}}`}}, "", false, -1},
		{"overflow", "", []exchange{{"POST", 200, `{"sandbox":{"vcpus":2},"session":{"id":"s1","startedAt":9223372036854775807,"timeout":1}}`}}, "", false, -1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const key = "0123456789abcdef"
			folder := filepath.Join(t.TempDir(), key)
			if err := os.Mkdir(folder, 0700); err != nil {
				t.Fatal(err)
			}
			dir, err := os.Open(folder)
			if err != nil {
				t.Fatal(err)
			}
			defer dir.Close()
			path := filepath.Join(folder, "sandbox.json")
			var previous []byte
			if tc.cache != "" {
				end := int64(4000)
				if tc.cache == "expired" {
					end = 2000
				}
				previous, _ = json.Marshal(sandboxSession{Name: "fx-" + key, ID: "cached", Expires: &end, VCPUs: 2})
				if tc.cache == "bad" {
					previous = []byte("broken")
				}
				if err := os.WriteFile(path, previous, 0600); err != nil {
					t.Fatal(err)
				}
			}
			client := persistentSandbox{vercelLogin{token: "fixture-secret"}, "team", "project", 4, dir}
			t.Setenv("GX_TEST_VERCEL_API_URL", "http://127.0.0.1:1234")
			old := http.DefaultTransport
			t.Cleanup(func() { http.DefaultTransport = old })
			calls := 0
			http.DefaultTransport = fixtureTransport(func(r *http.Request) (*http.Response, error) {
				if calls >= len(tc.steps) {
					t.Fatal("extra call", r.Method, r.URL)
				}
				step := tc.steps[calls]
				calls++
				if r.Method != step.method || r.Header.Get("Authorization") != "Bearer fx-test-token" {
					t.Fatal("wrong method or bearer")
				}
				if r.Method == "POST" {
					if r.URL.RequestURI() != "/v3/sandboxes?teamId=team" {
						t.Fatal(r.URL)
					}
					var obj map[string]any
					if err := json.NewDecoder(r.Body).Decode(&obj); err != nil {
						t.Fatal(err)
					}
					want := map[string]any{"name": "fx-" + key, "projectId": "project", "persistent": true, "timeout": float64(2700000), "resources": map[string]any{"vcpus": float64(4)}}
					if !reflect.DeepEqual(want, obj) {
						t.Fatal(obj)
					}
				} else if r.URL.RequestURI() != "/v2/sandboxes/fx-"+key+"?projectId=project&resume=true&teamId=team" {
					t.Fatal(r.URL)
				}
				return &http.Response{StatusCode: step.status, Body: io.NopCloser(strings.NewReader(step.reply))}, nil
			})
			state, newly, err := client.establish(context.Background(), time.UnixMilli(2000))
			if calls != len(tc.steps) {
				t.Fatalf("sent %d calls, want %d", calls, len(tc.steps))
			}
			raw, diskErr := os.ReadFile(path)
			if tc.fail != 0 {
				if err == nil || tc.fail > 0 && !isSandboxStatus(err, tc.fail) {
					t.Fatalf("got error %v", err)
				}
				if previous == nil && !errors.Is(diskErr, os.ErrNotExist) || string(raw) != string(previous) {
					t.Fatal("failed request changed saved state")
				}
				return
			}
			if err != nil || diskErr != nil || newly != tc.created || state.ID != tc.want {
				t.Fatalf("state %+v new %v errors %v %v", state, newly, err, diskErr)
			}
			var disk sandboxSession
			if json.Unmarshal(raw, &disk) != nil || !reflect.DeepEqual(disk, state) {
				t.Fatal(string(raw))
			}
			again, created, err := client.establish(context.Background(), time.UnixMilli(2001))
			if err != nil || created || !reflect.DeepEqual(again, state) {
				t.Fatal("reuse", err)
			}
		})
	}
}

func TestSandboxSyncLockCoversThePush(t *testing.T) {
	dir, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	expiry := time.Now().Add(time.Hour).UnixMilli()
	cache := sandboxSession{Name: "fx-" + filepath.Base(dir.Name()), ID: "live", VCPUs: 2, Expires: &expiry}
	data, err := json.Marshal(cache)
	if err != nil {
		t.Fatal(err)
	}
	if err = replaceRecord(dir, "sandbox.json", data); err != nil {
		t.Fatal(err)
	}
	client := persistentSandbox{dir: dir}
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		_, err := client.withSession(context.Background(), &syncReport{}, func(s sandboxSession, created bool) error {
			if s.ID != "live" || created {
				return errors.New("wrong cached session")
			}
			close(entered)
			<-release
			return nil
		})
		done <- err
	}()
	select {
	case <-entered:
	case err := <-done:
		t.Fatal("failed before upload", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	_, err = client.withSession(ctx, &syncReport{}, func(sandboxSession, bool) error { return errors.New("overlapping uploads") })
	cancel()
	close(release)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("waiter: %v", err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err = client.withSession(context.Background(), &syncReport{}, func(sandboxSession, bool) error { return nil }); err != nil {
		t.Fatal(err)
	}
}
