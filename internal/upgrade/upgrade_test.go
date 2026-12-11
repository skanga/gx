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
