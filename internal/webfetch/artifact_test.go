package webfetch_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"gx/internal/model"
	"gx/internal/session"
	"gx/internal/webfetch"
)

func TestBinaryFetchAcrossResume(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	if runtime.GOOS != "windows" {
		alias := filepath.Join(t.TempDir(), "alias")
		if err := os.Symlink(root, alias); err != nil {
			t.Fatal(err)
		}
		root = filepath.Join(alias, "profiles", "gx")
	}
	s, err := session.Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if s != nil {
			s.Close()
		}
	}()
	target, err := webfetch.ParseArguments(`{"url":"https://example.com/download"}`)
	if err != nil {
		t.Fatal(err)
	}
	body := []byte("%PDF-1.5\x00binary-content")
	handle := fmt.Sprintf("artifact-%x.pdf", sha256.Sum256(body))
	requests := 0
	fetch := func(ctx context.Context, u *url.URL) (*webfetch.Response, error) {
		requests++
		return &webfetch.Response{URL: u, Status: 200, ContentType: "application/pdf", Body: body}, nil
	}
	var c webfetch.Cache
	run := func(hit bool) string {
		t.Helper()
		var progress []string
		var completions []webfetch.Completion
		events := webfetch.Events{
			Progress: func(id, text string) {
				if id != "one" {
					t.Error(id)
				}
				progress = append(progress, text)
			},
			Complete: func(id string, c webfetch.Completion) {
				if id != "one" {
					t.Error(id)
				}
				completions = append(completions, c)
			},
		}
		result, err := webfetch.RunWithTransport(&c, context.Background(), target, s, events, "one", fetch)
		if len(completions) != 1 {
			t.Fatalf("completions %v error %v", completions, err)
		}
		completion := completions[0]
		if completion.Bytes != len(body) || completion.Status != 200 || completion.URL != "https://example.com/download" || completion.CacheHit != hit || completion.Artifact != "stored" || completion.DurationMS < 0 {
			t.Fatalf("completion %+v", completion)
		}
		if hit && len(progress) != 0 || !hit && !slices.Equal(progress, []string{"Fetching " + completion.URL, "Converting " + completion.URL}) {
			t.Fatalf("progress %v", progress)
		}
		if err != nil {
			t.Fatal(err)
		}
		for _, want := range []string{"<content_kind>binary</content_kind>", fmt.Sprintf("<cache_hit>%t</cache_hit>", hit), "<artifact_handle>" + handle + "</artifact_handle>", "<artifact_retention>session</artifact_retention>", fmt.Sprintf("<artifact_bytes>%d</artifact_bytes>", len(body))} {
			if !strings.Contains(result, want) {
				t.Fatalf("missing %s in %s", want, result)
			}
		}
		if strings.Contains(result, "binary-content") {
			t.Fatal("raw bytes in transcript")
		}
		return result
	}
	result := run(false)
	call := model.Call{ID: "one", Name: "web_fetch", Arguments: `{"url":"https://example.com/download"}`}
	for _, msg := range []model.Message{{Role: "user", Content: "download"}, {Role: "assistant", Calls: []model.Call{call}}} {
		if err := s.Append(msg); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Start(call, "approved"); err != nil {
		t.Fatal(err)
	}
	if err := s.Finish(call.ID, "completed", result, nil); err != nil {
		t.Fatal(err)
	}
	run(true)
	id := s.ID()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = session.OpenID(root, repo, id)
	if err != nil {
		t.Fatal(err)
	}
	path, err := s.WebArtifactPath(handle)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(path) != fmt.Sprintf("%x", sha256.Sum256(body)) || filepath.Base(filepath.Dir(path)) != "blobs" {
		t.Fatal(path)
	}
	ops := s.Operations()
	if len(ops) != 1 || !strings.Contains(ops[0].Result, "<artifact_path>"+path+"</artifact_path>") {
		t.Fatal(ops)
	}
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(data, body) {
		t.Fatal(data, err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm()&0222 != 0 {
		t.Fatalf("expected a read-only file %v %v", info, err)
	}
	if runtime.GOOS == "windows" {
		if err := os.Chmod(path, 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	run(false)
	run(true)
	if requests != 2 {
		t.Fatalf("expected exactly two fetches, got %d", requests)
	}
}

func TestBinaryCacheBelongsToSession(t *testing.T) {
	target, err := webfetch.ParseArguments(`{"url":"https://example.com/file"}`)
	if err != nil {
		t.Fatal(err)
	}
	root, repo := t.TempDir(), t.TempDir()
	first, err := session.Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := session.Open(root, repo, false)
	if err != nil {
		t.Fatal(err)
	}
	defer second.Close()
	var cache webfetch.Cache
	requests := 0
	fetch := func(context.Context, *url.URL) (*webfetch.Response, error) {
		u, _ := url.Parse("https://example.com/file")
		requests++
		return &webfetch.Response{URL: u, Status: 200, Body: []byte{0, 1}}, nil
	}
	for _, tc := range []struct {
		store    webfetch.ArtifactStore
		hit      bool
		artifact string
	}{
		{first, false, "stored"}, {second, false, "stored"}, {second, true, "stored"}, {nil, false, "unavailable"}, {nil, false, "unavailable"},
	} {
		var got webfetch.Completion
		events := webfetch.Events{Complete: func(_ string, c webfetch.Completion) { got = c }}
		result, err := webfetch.RunWithTransport(&cache, context.Background(), target, tc.store, events, "one", fetch)
		if err != nil || got.Artifact != tc.artifact || got.CacheHit != tc.hit || got.Bytes != 2 {
			t.Fatal(got, err)
		}
		if strings.Contains(result, "<artifact_handle>") != (tc.store != nil) {
			t.Fatal(result)
		}
	}
	if requests != 4 {
		t.Fatal(requests)
	}
}
