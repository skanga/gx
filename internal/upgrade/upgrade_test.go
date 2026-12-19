package upgrade

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

type releaseTransport func(*http.Request) (*http.Response, error)

func (f releaseTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestInstallVerifiedRelease(t *testing.T) {
	for _, scenario := range []string{"stable", "dev", "downgrade", "checksum mismatch", "missing executable", "corrupt archive", "invalid version", "bad revision", "older dev"} {
		t.Run(scenario, func(t *testing.T) {
			channel := "stable"
			current := Build{Version: "1.0.0", Channel: "stable"}
			tag := "v1.2.3"
			if scenario == "dev" || scenario == "bad revision" || scenario == "older dev" {
				channel = "dev"
				tag = "dev-abcdef0123456789"
			}
			if scenario == "older dev" {
				current = Build{Channel: "dev", Revision: "1234567", Version: "0.0.1", Number: 55}
			}
			if scenario == "downgrade" {
				current.Version = "2.0.0"
			}
			var archive bytes.Buffer
			gz := gzip.NewWriter(&archive)
			tw := tar.NewWriter(gz)
			exe := "gx"
			if runtime.GOOS == "windows" {
				exe += ".exe"
			}
			if scenario == "missing executable" {
				exe = "somewhere/gx"
			}
			content := []byte("replacement fixture")
			if err := tw.WriteHeader(&tar.Header{Name: exe, Mode: 0755, Size: int64(len(content))}); err != nil {
				t.Fatal(err)
			}
			if _, err := tw.Write(content); err != nil {
				t.Fatal(err)
			}
			if err := tw.Close(); err != nil {
				t.Fatal(err)
			}
			if err := gz.Close(); err != nil {
				t.Fatal(err)
			}
			if scenario == "corrupt archive" {
				archive.Reset()
				archive.WriteString("not an archive")
			}
			asset := "gx-" + runtime.GOOS + "-" + runtime.GOARCH + ".tar.gz"
			var requests int
			client := &http.Client{Transport: releaseTransport(func(req *http.Request) (*http.Response, error) {
				requests++
				var data []byte
				switch req.URL.String() {
				case releaseAPI:
					data = []byte(`{"tag_name":"v1.2.3"}`)
					if scenario == "invalid version" {
						data = []byte(`{"tag_name":"vv1.2.3"}`)
					}
				case releases + "dev/latest.json":
					data = []byte(`{"version":"1.1.0","commit":"abcdef0123456789","build":54}`)
					if scenario == "bad revision" {
						data = []byte(`{"version":"1.1.0","commit":"bad"}`)
					}
				case releases + tag + "/" + asset:
					data = archive.Bytes()
				case releases + tag + "/" + asset + ".sha256":
					hash := sha256.Sum256(archive.Bytes())
					if scenario == "checksum mismatch" {
						hash[0]++
					}
					data = []byte(fmt.Sprintf("%x  %s\n", hash, asset))
				default:
					return nil, fmt.Errorf("unexpected URL %s", req.URL)
				}
				return &http.Response{Body: io.NopCloser(bytes.NewReader(data)), ContentLength: int64(len(data)), StatusCode: 200}, nil
			})}
			path := filepath.Join(t.TempDir(), "gx")
			if err := os.WriteFile(path, []byte("original"), 0755); err != nil {
				t.Fatal(err)
			}
			u, err := newUpdater(path, client)
			if err != nil {
				t.Fatal(err)
			}
			r, err := u.run(context.Background(), current, channel)
			got, readErr := os.ReadFile(path)
			if readErr != nil {
				t.Fatal(readErr)
			}
			switch scenario {
			case "stable", "dev":
				if err != nil || !r.Changed || string(got) != string(content) || requests != 3 {
					t.Fatal(r, err, requests)
				}
			case "downgrade", "older dev":
				if err != nil || r.Changed || string(got) != "original" || requests != 1 {
					t.Fatal(r, err, requests)
				}
			default:
				if err == nil || r.Changed || string(got) != "original" {
					t.Fatal(r, err, requests)
				}
			}
		})
	}
}

func TestDevRevisionPrefix(t *testing.T) {
	a := Build{Channel: "dev", Version: "0.1.0", Revision: "ABCDEF0"}
	b := Build{Channel: "dev", Version: "0.1.0", Revision: "abcdef012345678"}
	if newer(a, b) {
		t.Fatal("same revision")
	}
	b.Revision = strings.Repeat("2", 40)
	if !newer(a, b) {
		t.Fatal("different revision")
	}
}

// TestPackagedUpgrade feeds the updater the exact files produced by the
// packaging script. Only the HTTP transport is substituted.
func TestPackagedUpgrade(t *testing.T) {
	dir := os.Getenv("GX_TEST_RELEASE_DIR")
	if dir == "" {
		t.Skip("set GX_TEST_RELEASE_DIR to the absolute package directory")
	}
	asset := "gx-" + runtime.GOOS + "-" + runtime.GOARCH + ".tar.gz"
	client := &http.Client{Transport: releaseTransport(func(req *http.Request) (*http.Response, error) {
		var body io.ReadCloser
		if req.URL.String() == releaseAPI {
			body = io.NopCloser(strings.NewReader(`{"tag_name":"v1.2.3"}`))
		} else {
			name, ok := strings.CutPrefix(req.URL.String(), releases+"v1.2.3/")
			if !ok || name != asset && name != asset+".sha256" {
				return nil, fmt.Errorf("unexpected URL %s", req.URL)
			}
			f, err := os.Open(filepath.Join(dir, name))
			if err != nil {
				return nil, err
			}
			body = f
		}
		return &http.Response{StatusCode: http.StatusOK, Body: body, ContentLength: -1}, nil
	})}
	exe := "gx"
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	path := filepath.Join(t.TempDir(), exe)
	if err := os.WriteFile(path, []byte("old"), 0755); err != nil {
		t.Fatal(err)
	}
	u, err := newUpdater(path, client)
	if err != nil {
		t.Fatal(err)
	}
	current := Build{Version: "0.0.0", Channel: "stable"}
	for _, want := range []bool{true, false} {
		result, err := u.run(context.Background(), current, "stable")
		if err != nil || result.Changed != want {
			t.Fatal(result, err)
		}
		current = result.Latest
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	archive, err := os.Open(filepath.Join(dir, asset))
	if err != nil {
		t.Fatal(err)
	}
	defer archive.Close()
	gz, err := gzip.NewReader(archive)
	if err != nil {
		t.Fatal(err)
	}
	defer gz.Close()
	reader := tar.NewReader(gz)
	for {
		header, err := reader.Next()
		if err != nil {
			t.Fatal(err)
		}
		if header.Name == exe {
			want, err := io.ReadAll(io.LimitReader(reader, int64(len(got))+1))
			if err != nil || !bytes.Equal(got, want) {
				t.Fatal("installed executable differs from release", err)
			}
			return
		}
	}
}
