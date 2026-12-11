package runner

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestIsolatedNetwork(t *testing.T) {
	for _, tc := range []struct {
		args    []string
		mode    string
		domains []string
	}{
		{nil, "deny-all", nil}, {[]string{"--network", "allow-all"}, "allow-all", nil},
		{[]string{"--allow-domain", "a.test", "--allow-domain", "b.test"}, "custom", []string{"a.test", "b.test"}},
		{[]string{"--network", "allow-all", "--allow-domain", "a.test"}, "", nil},
		{[]string{"--network=allow-all"}, "", nil}, {[]string{"--network", "invalid"}, "", nil},
	} {
		n, err := isolatedNetwork("test", tc.args)
		if (err != nil) != (tc.mode == "") || err == nil && (n.Mode != tc.mode || !slices.Equal(n.Domains, tc.domains)) {
			t.Fatal(tc, n, err)
		}
	}
}

func TestIsolatedLifecycle(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the sandbox collector uses GNU find")
	}
	root, remote := t.TempDir(), t.TempDir()
	state := filepath.Join(t.TempDir(), "0123456789abcdef")
	backPut(t, state, "manifest.json", "persistent sentinel")
	backPut(t, state, "pending/record", "pending sentinel")
	backPut(t, root, "input", "original")
	backPut(t, root, ".gitignore", "secret\n")
	backPut(t, root, "secret", "private")
	if b, err := exec.Command("git", "init", "-q", root).CombinedOutput(); err != nil {
		t.Fatal(string(b), err)
	}
	ignoreConfig := t.TempDir()
	backPut(t, ignoreConfig, "git/ignore", "*.global\n")
	t.Setenv("XDG_CONFIG_HOME", ignoreConfig)
	t.Setenv("HOME", ignoreConfig)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("GX_TEST_VERCEL_API_URL", "http://127.0.0.1:1234")
	t.Setenv("VERCEL_TOKEN", "iso-token")
	t.Setenv("GX_ISO_PRIVATE", "hidden")
	args := []string{"run", "--contract", "1", "--mode", "isolated", "--root", root, "--cwd", root, "--state", state, "--team", "team", "--team-slug", "slug", "--project", "project", "--project-name", "prj", "--user-id", "user", "--token-sha256", fmt.Sprintf("%x", sha256.Sum256([]byte("iso-token"))), "--grace-ms", "5000", "--include", "secret", "--bring-back", "out", "--profile", "test", "--allow-domain", "a.test", "--env", "GX_ISO_PRIVATE", "--", "cat input; printf changed > input; exit 7"}
	prev := http.DefaultTransport
	defer func() { http.DefaultTransport = prev }()
	var sandbox, prefix string
	var deleted, uploaded []string
	var runs, collections, lists, uploads int
	failUpload := false
	http.DefaultTransport = fixtureTransport(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "Bearer fx-test-token" {
			t.Fatal("bad auth")
		}
		var body bytes.Buffer
		status := 200
		switch {
		case r.Method == "GET" && r.URL.Path == "/v2/sandboxes":
			prefix = r.URL.Query().Get("namePrefix")
			lists++
			if r.URL.Query().Get("until") == "next" {
				body.WriteString(`{"sandboxes":[]}`)
				break
			}
			if !strings.HasPrefix(prefix, "fx-iso-") || r.URL.Query().Get("project") != "project" {
				t.Fatal(r.URL)
			}
			entries := []map[string]any{}
			for _, entry := range []struct {
				name, status string
				created      int64
			}{{prefix + "000000000001", "stopped", 1}, {prefix + "000000000002", "running", 1}, {prefix + "000000000003", "stopped", time.Now().UnixMilli()}, {"other", "stopped", 1}, {prefix + "000000000004", "", 1}} {
				entries = append(entries, map[string]any{"name": entry.name, "status": entry.status, "createdAt": entry.created})
			}
			json.NewEncoder(&body).Encode(map[string]any{"sandboxes": entries, "pagination": map[string]string{"next": "next"}})
		case r.Method == "DELETE":
			deleted = append(deleted, filepath.Base(r.URL.Path))
			if r.Context().Err() != nil {
				t.Fatal("cleanup used cancelled context")
			}
		case r.URL.Path == "/v3/sandboxes":
			var req struct {
				Name, ProjectID string
				Persistent      *bool
				NetworkPolicy   sandboxNetwork
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatal(err)
			}
			if req.ProjectID != "project" || req.Persistent == nil || *req.Persistent || req.NetworkPolicy.Mode != "custom" || !slices.Equal(req.NetworkPolicy.Domains, []string{"a.test"}) || !strings.HasPrefix(req.Name, prefix) || !lowerHex(strings.TrimPrefix(req.Name, prefix), 12) {
				t.Fatal(req)
			}
			if req.Name == sandbox {
				t.Fatal("reused sandbox")
			}
			sandbox = req.Name
			fmt.Fprintf(&body, `{"sandbox":{"vcpus":2,"expiresAt":%d},"session":{"id":"iso"}}`, time.Now().Add(time.Hour).UnixMilli())
		case r.URL.Path == "/v2/sandboxes/sessions/iso/fs/write":
			uploads++
			if uploads == 1 {
				status = 400
				body.WriteString(`{"error":{"stderr":"tar: Cannot open: No such file or directory"}}`)
				break
			}
			if failUpload {
				status = 410
				break
			}
			gz, err := gzip.NewReader(r.Body)
			if err != nil {
				t.Fatal(err)
			}
			defer gz.Close()
			tr := tar.NewReader(gz)
			for {
				h, err := tr.Next()
				if err == io.EOF {
					break
				}
				if err != nil || !filepath.IsLocal(h.Name) {
					t.Fatal(err)
				}
				data, err := io.ReadAll(tr)
				if err != nil {
					t.Fatal(err)
				}
				if h.Name == ".git/info/exclude" && !bytes.Contains(data, []byte("*.global\n")) {
					t.Fatal("global ignore rules missing")
				}
				uploaded = append(uploaded, h.Name)
				backPut(t, remote, h.Name, string(data))
			}
		case r.URL.Path == "/v2/sandboxes/sessions/iso/cmd":
			var req struct {
				Command, Cwd string
				Args         []string
				Env          map[string]string
				Sudo         bool
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatal(err)
			}
			var out, log bytes.Buffer
			code := 0
			switch {
			case req.Command == "id":
				out.WriteString("user\n")
			case req.Sudo:
			case req.Command == "bash":
				switch {
				case req.Cwd == "":
					req.Args[3] = remote
				case req.Args[1] == sandboxWrapper:
					runs++
					if len(req.Env) != 0 || req.Cwd != root {
						t.Fatal("isolated environment or cwd")
					}
					req.Args[3] = filepath.Join(remote, ".git", filepath.Base(req.Args[3]))
					req.Args[4] = remote
				default:
					collections++
					if req.Cwd != root {
						t.Fatal("collector source", req.Cwd)
					}
				}
				cmd := exec.CommandContext(r.Context(), "bash", req.Args...)
				cmd.Dir = remote
				cmd.Stdout = &out
				cmd.Stderr = &log
				var e *exec.ExitError
				if err := cmd.Run(); errors.As(err, &e) {
					code = e.ExitCode()
				} else if err != nil {
					t.Fatal(err)
				}
			default:
				t.Fatal(req)
			}
			enc := json.NewEncoder(&body)
			enc.Encode(map[string]string{"stream": "stdout", "data": out.String()})
			enc.Encode(map[string]string{"stream": "stderr", "data": log.String()})
			fmt.Fprintf(&body, `{"command":{"id":"cmd","exitCode":%d}}`, code)
		default:
			t.Fatalf("unexpected %s %s", r.Method, r.URL)
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(&body)}, nil
	})
	var out, log bytes.Buffer
	code := runBuiltin(context.Background(), args, &out, &log)
	if code != 7 || out.String() != "original" || !strings.Contains(log.String(), "1 file saved in ") {
		t.Fatalf("code=%d stdout=%q stderr=%s", code, &out, &log)
	}
	if uploads != 2 || lists != 2 || !slices.Equal(deleted, []string{prefix + "000000000001", sandbox}) || runs != 1 || collections != 1 || slices.Contains(uploaded, "secret") || !slices.Contains(uploaded, ".git/info/exclude") {
		t.Fatal(deleted, runs, collections, uploaded)
	}
	files, err := filepath.Glob(filepath.Join(state, "runs", "*", "input"))
	if err != nil || len(files) != 1 {
		t.Fatal(files, err)
	}
	for file, want := range map[string]string{files[0]: "changed", filepath.Join(root, "input"): "original", filepath.Join(state, "manifest.json"): "persistent sentinel", filepath.Join(state, "pending", "record"): "pending sentinel"} {
		b, err := os.ReadFile(file)
		if err != nil || string(b) != want {
			t.Fatal(file, string(b), err)
		}
	}
	failUpload = true
	deleted = nil
	log.Reset()
	if code := runBuiltin(context.Background(), args, &out, &log); code != 125 || runs != 1 || collections != 1 || len(deleted) != 2 || deleted[1] != sandbox {
		t.Fatal(code, runs, collections, deleted, &log)
	}
}

func TestPruneIsolatedRuns(t *testing.T) {
	state, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer state.Close()
	for i := 0; i < 23; i++ {
		rel := fmt.Sprintf("runs/%016x", i)
		backPut(t, state.Name(), rel+"/out", "result")
		stamp := time.Unix(int64(i+100), 0)
		if err := os.Chtimes(filepath.Join(state.Name(), rel), stamp, stamp); err != nil {
			t.Fatal(err)
		}
	}
	pruneIsolatedRuns(state)
	entries, err := os.ReadDir(filepath.Join(state.Name(), "runs"))
	if err != nil || len(entries) != 20 || entries[0].Name() != "0000000000000003" {
		t.Fatal(entries, err)
	}
}
