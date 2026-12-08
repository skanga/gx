package runner

import (
	"archive/tar"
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
	"reflect"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestWorkspaceUploadAndRetry(t *testing.T) {
	root := t.TempDir()
	dir, err := os.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer dir.Close()
	write := func(path, text string) {
		t.Helper()
		path = filepath.Join(root, path)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	git := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = root
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %s %v", args, b, err)
		}
	}
	git("init", "-q")
	write(".gitignore", "build/\n*.private\n")
	write("a.private", "tracked")
	git("add", "-f", "a.private")
	write("build/dist/data", "included")
	write("build/dist/.git/internal", "private metadata")
	write("ignore.private", "private")
	write("normal", "first")
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "secret"), []byte("outside"), 0600); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if err := os.Symlink(outside, filepath.Join(root, "link")); err != nil {
			t.Fatal(err)
		}
	}
	readManifest := func() []byte {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir.Name(), "manifest.json"))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	marker := "existing-generation"
	if err := replaceRecord(dir, "manifest.json", []byte(`{"generation":"existing-generation","files":{}}`)); err != nil {
		t.Fatal(err)
	}
	client := persistentSandbox{dir: dir, team: "team", project: "project", login: vercelLogin{token: "secret-test-token"}}
	end := time.Now().Add(time.Hour).UnixMilli()
	if err := client.saveSession(sandboxSession{Name: "fx-" + filepath.Base(dir.Name()), ID: "session", Expires: &end, VCPUs: 2}); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GX_TEST_VERCEL_API_URL", "http://127.0.0.1:1234")
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	var uploads int
	fail := false
	content := map[string]string{}
	http.DefaultTransport = fixtureTransport(func(r *http.Request) (*http.Response, error) {
		body := ""
		status := 200
		switch r.URL.Path {
		case "/v2/sandboxes/sessions/session/cmd":
			body = fmt.Sprintf("{\"stream\":\"stdout\",\"data\":%q}\n{\"command\":{\"exitCode\":0}}\n", marker)
		case "/v2/sandboxes/sessions/session/fs/write":
			uploads++
			if r.Header.Get("Content-Type") != "application/gzip" || r.ContentLength <= 0 || r.Header.Get("X-Cwd") != filepath.ToSlash(root) || r.Header.Get("Authorization") != "Bearer fx-test-token" {
				t.Fatal("incorrect upload headers")
			}
			if fail {
				status = 503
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
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				b, err := io.ReadAll(tr)
				if err != nil {
					t.Fatal(err)
				}
				if h.Typeflag == tar.TypeSymlink {
					if h.Name != "link" || h.Linkname != outside || len(b) != 0 {
						t.Fatal("symlink was followed")
					}
					content[h.Name] = "symlink"
				} else {
					content[h.Name] = string(b)
				}
			}
			if gen, ok := content[".git/fx-generation"]; ok {
				marker = gen
			}
		default:
			t.Fatal(r.URL)
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}, nil
	})
	const runID = "0123456789abcdef"
	upload := func() (syncReport, error) {
		_, r, e := client.uploadWorkspace(context.Background(), root, runID, []string{"build/dist", "not-here", "link/secret"}, []string{"build/result"})
		return r, e
	}
	r, err := upload()
	if err != nil || !r.Complete || uploads != 1 || !reflect.DeepEqual(r.Missing, []string{"not-here", "link/secret"}) {
		t.Fatal(r, err, uploads)
	}
	for k, v := range map[string]string{"a.private": "tracked", "normal": "first", "build/dist/data": "included", ".git/fx-bring-back": "build/result\x00"} {
		if content[k] != v {
			t.Fatal(k, content)
		}
	}
	for _, k := range []string{"ignore.private", "build/dist/.git/internal", "link/secret", ".git/config"} {
		if _, ok := content[k]; ok {
			t.Fatalf("unexpected archived path %q", k)
		}
	}
	if _, err := upload(); err != nil || uploads != 1 {
		t.Fatal("unchanged files resent", err, uploads)
	}
	before := string(readManifest())
	write("normal", "second edition")
	if err := os.Remove(filepath.Join(root, "a.private")); err != nil {
		t.Fatal(err)
	}
	fail = true
	if _, err := upload(); err == nil || string(readManifest()) != before {
		t.Fatal("failed upload committed local state", err)
	}
	fail = false
	clear(content)
	r, err = upload()
	if err != nil || r.Sent != 1 || r.Deleted != 1 || content[".git/fx-delete-"+runID] != "a.private\x00" || content["normal"] != "second edition" {
		t.Fatal(r, err, content)
	}
	var manifest struct{ Files map[string]syncRecord }
	if err := json.Unmarshal(readManifest(), &manifest); err != nil || manifest.Files["normal"].Hash != fmt.Sprintf("%x", sha256.Sum256([]byte("second edition"))) {
		t.Fatal("manifest hash mismatch", err)
	}
}

func TestIncompleteSyncRetainsPriorFiles(t *testing.T) {
	plan, err := planSync(context.Background(), t.TempDir(), syncListing{}, map[string]syncRecord{"unseen": {Size: 4}})
	if err != nil || len(plan.removed) != 0 || plan.next["unseen"].Size != 4 {
		t.Fatal(plan, err)
	}
}
