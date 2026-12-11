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
	"strings"
	"testing"
	"time"
)

// Drive the private CLI contract through setup, upload, exec and return. Only
// the service boundary is replaced. The wrapper and collector run in a second
// Git checkout and the test command is the real Go tool.
func TestBuiltinRemoteRepair(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("fixture runs the Linux sandbox commands locally")
	}
	root, remote := t.TempDir(), t.TempDir()
	for _, d := range []string{root, remote} {
		if b, err := exec.Command("git", "init", "-q", d).CombinedOutput(); err != nil {
			t.Fatalf("%s: %v", b, err)
		}
	}
	backPut(t, root, "go.mod", "module example.org/fixture\n\ngo 1.23\n")
	backPut(t, root, "add.go", "package fixture\nfunc Add(a,b int) int { return a-b }\n")
	backPut(t, root, "add_test.go", "package fixture\nimport \"testing\"\nfunc TestAdd(t *testing.T){if Add(2,1)!=3 {t.Fatal(\"broken addition\")}}\n")
	t.Setenv("VERCEL_TOKEN", "test-token")
	t.Setenv("GX_TEST_VERCEL_API_URL", "http://127.0.0.1:1234")
	state := filepath.Join(t.TempDir(), "0123456789abcdef")
	args := []string{"run", "--contract", "1", "--mode", "remote", "--root", root, "--cwd", root, "--state", state, "--team", "team", "--project", "project", "--team-slug", "slug", "--project-name", "repo", "--user-id", "user", "--token-sha256", fmt.Sprintf("%x", sha256.Sum256([]byte("test-token"))), "--grace-ms", "5000", "--vcpus", "4", "--"}
	previous := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = previous })
	var creates, execs, uploads, extends, resizes int
	failBack := false
	http.DefaultTransport = fixtureTransport(func(r *http.Request) (*http.Response, error) {
		if r.Header.Get("Authorization") != "Bearer fx-test-token" || r.URL.Host != "127.0.0.1:1234" {
			t.Fatal("unexpected destination or credentials")
		}
		var events bytes.Buffer
		status := 200
		switch r.URL.Path {
		case "/v3/sandboxes":
			creates++
			fmt.Fprintf(&events, `{"sandbox":{"vcpus":2,"expiresAt":%d},"session":{"id":"s"}}`, time.Now().Add(10*time.Minute).UnixMilli())
		case "/v2/sandboxes/fx-0123456789abcdef":
			if r.Method != http.MethodPatch {
				t.Fatal("unexpected lookup", r.Method)
			}
			var patch struct{ Resources struct{ VCPUs, Memory int } }
			if err := json.NewDecoder(r.Body).Decode(&patch); err != nil || patch.Resources.VCPUs != 4 || patch.Resources.Memory != 8192 {
				t.Fatal("incorrect resize", patch, err)
			}
			resizes++
			events.WriteString(`{"sandbox":{"vcpus":2}}`)
		case "/v2/sandboxes/sessions/s/extend-timeout":
			extends++
		case "/v2/sandboxes/sessions/s/fs/write":
			uploads++
			if r.Header.Get("X-Cwd") != root {
				t.Fatal("wrong upload directory")
			}
			z, err := gzip.NewReader(r.Body)
			if err != nil {
				t.Fatal(err)
			}
			defer z.Close()
			tr := tar.NewReader(z)
			for {
				h, err := tr.Next()
				if err == io.EOF {
					break
				}
				if err != nil || !filepath.IsLocal(h.Name) || h.Typeflag != tar.TypeReg {
					t.Fatal("bad fixture archive", err)
				}
				data, err := io.ReadAll(tr)
				if err != nil {
					t.Fatal(err)
				}
				backPut(t, remote, h.Name, string(data))
			}
		case "/v2/sandboxes/sessions/s/cmd":
			var req struct {
				Command string
				Args    []string
				Cwd     string
				Sudo    bool
			}
			if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
				t.Fatal(err)
			}
			var out, log bytes.Buffer
			code := 0
			switch {
			case req.Command == "id":
				out.WriteString("user\n")
			case req.Command == "cat":
				data, err := os.ReadFile(filepath.Join(remote, ".git/fx-generation"))
				if err != nil {
					code = 1
				} else {
					out.Write(data)
				}
			case req.Command == "bash" && req.Sudo:
			case req.Command == "bash" && len(req.Args) > 1 && strings.Contains(req.Args[1], "git init"):
				backPut(t, remote, ".git/fx-generation", req.Args[4])
			case req.Command == "bash" && req.Cwd == root:
				if req.Args[1] == sandboxWrapper {
					execs++
					req.Args[3] = filepath.Join(remote, ".git", filepath.Base(req.Args[3]))
					req.Args[4] = remote
				} else if failBack {
					status = 503
					break
				}
				c := exec.CommandContext(r.Context(), "bash", req.Args...)
				c.Dir = remote
				c.Stdout = &out
				c.Stderr = &log
				var exit *exec.ExitError
				if err := c.Run(); errors.As(err, &exit) {
					code = exit.ExitCode()
				} else if err != nil {
					t.Fatal(err)
				}
			default:
				t.Fatalf("unexpected command %s", req.Command)
			}
			e := json.NewEncoder(&events)
			e.Encode(map[string]string{"stream": "stdout", "data": out.String()})
			e.Encode(map[string]string{"stream": "stderr", "data": log.String()})
			fmt.Fprintf(&events, `{"command":{"id":"c","exitCode":%d}}`, code)
		default:
			t.Fatal(r.URL)
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(&events)}, nil
	})
	invoke := func(command string, want int) string {
		var out, log bytes.Buffer
		if got := runBuiltin(context.Background(), append(args, command), &out, &log); got != want {
			t.Fatalf("exit %d, want %d: %s %s", got, want, &out, &log)
		}
		return out.String() + log.String()
	}
	if log := invoke("go test ./...", 1); !strings.Contains(log, "broken addition") || !strings.Contains(log, "vcpus 4 applies from the next session") {
		t.Fatal(log)
	}
	failBack = true
	if log := invoke("sed -i 's/return a-b/return a+b/' add.go && go test ./...", 0); !strings.Contains(log, "did not bring back the files") {
		t.Fatal(log)
	}
	pending, err := os.ReadDir(filepath.Join(state, "pending"))
	if err != nil || len(pending) != 1 {
		t.Fatal(pending, err)
	}
	failBack = false
	if log := invoke("go test ./...", 0); !strings.Contains(log, "1 file back") {
		t.Fatal(log)
	}
	if pending, err = os.ReadDir(filepath.Join(state, "pending")); err != nil || len(pending) != 0 {
		t.Fatal(pending, err)
	}
	data, err := os.ReadFile(filepath.Join(root, "add.go"))
	if err != nil || !strings.Contains(string(data), "return a+b") {
		t.Fatal(string(data), err)
	}
	if creates != 1 || uploads != 1 || execs != 3 || extends < 1 || resizes != 1 {
		t.Fatalf("creates=%d uploads=%d execs=%d extends=%d resizes=%d", creates, uploads, execs, extends, resizes)
	}
	// A later transfer fails and leaves a pending run. Lose its remote marker
	// and damage both local records before the next invocation.
	failBack = true
	if log := invoke("true", 0); !strings.Contains(log, "did not bring back the files") {
		t.Fatal(log)
	}
	failBack = false
	if err := os.Remove(filepath.Join(remote, ".git/fx-generation")); err != nil {
		t.Fatal(err)
	}
	backPut(t, state, backJournalName, "damaged journal\n")
	backPut(t, state, "manifest.json", "{")
	recoveryNotes := []string{"the sync record for this repository could not be read", "the sync journal was damaged", "files from 1 earlier stopped run were not brought back"}
	recovered := invoke("go test ./...", 0)
	next := invoke("true", 0)
	for _, note := range recoveryNotes {
		if strings.Count(recovered, note) != 1 || strings.Contains(next, note) {
			t.Fatalf("recovery note %q: first %q, next %q", note, recovered, next)
		}
	}
	if b, err := os.ReadFile(filepath.Join(state, backJournalName+".damaged")); err != nil || string(b) != "damaged journal\n" {
		t.Fatalf("damaged journal: %q, %v", b, err)
	}
	// Simulate unavailable pending storage. Cleanup diagnostics must preserve
	// the command's exit status and explain the effect on the next run.
	if err := os.RemoveAll(filepath.Join(state, "pending")); err != nil {
		t.Fatal(err)
	}
	backPut(t, state, "pending", "unavailable")
	if log := invoke("exit 7", 7); !strings.Contains(log, "could not record the files this run left in the sandbox") || !strings.Contains(log, "the next run may not bring them back") {
		t.Fatal(log)
	}
	c := exec.Command("go", "test", "./...")
	c.Dir = root
	if b, err := c.CombinedOutput(); err != nil {
		t.Fatalf("local checkout still fails: %s %v", b, err)
	}
}
