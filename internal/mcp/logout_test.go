package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type revocationRoundTrip func(*http.Request) (*http.Response, error)

func (f revocationRoundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestLogoutSavedGrant(t *testing.T) {
	storage, cwd := t.TempDir(), t.TempDir()
	dir := filepath.Join(storage, "mcp-credentials")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	cfg := []byte(`{"mcpServers":{"docs":{"type":"http","url":"https://docs.example/mcp"},"local":{"command":"false"}}}`)
	if err := os.WriteFile(filepath.Join(storage, "mcp.json"), cfg, 0600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "credentials-v3.json")
	data := []byte(`{"version":2,"servers":[
	{"name":"docs","url":"https://docs.example/mcp","credential":"{\"access\":\"unused\",\"refresh\":\"example\",\"method\":\"client_secret_basic\",\"client_id\":\"public\",\"client_secret\":\"fixture\",\"revocation_endpoint\":\"https://issuer.example/revoke\"}"},
	{"name":"docs","url":"https://docs.example/mcp","workspace":"/other","credential":"keep","future":true},
	{"name":"docs","url":"https://elsewhere.example/mcp","credential":"keep"}]}`)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	calls := 0
	http.DefaultTransport = revocationRoundTrip(func(r *http.Request) (*http.Response, error) {
		calls++
		id, secret, ok := r.BasicAuth()
		if !ok || id != "public" || secret != "fixture" || r.URL.String() != "https://issuer.example/revoke" || r.Method != "POST" || r.FormValue("token_type_hint") != "refresh_token" || r.FormValue("token") != "example" {
			t.Error("unexpected revocation request")
		}
		return &http.Response{StatusCode: 204, Body: io.NopCloser(strings.NewReader(""))}, nil
	})
	run := func(name string) (string, error) {
		var out bytes.Buffer
		err := Command(context.Background(), storage, cwd, []string{"logout", name}, &out, io.Discard)
		return out.String(), err
	}
	if msg, err := run("docs"); err != nil || msg != "Signed out of docs.\n" {
		t.Fatal(msg, err)
	}
	raw, err := os.ReadFile(path)
	var doc credentialDocument
	if err != nil || json.Unmarshal(raw, &doc) != nil || len(doc.Servers) != 2 || !bytes.Contains(doc.Servers[0], []byte(`"future":true`)) {
		t.Fatalf("other credentials changed")
	}
	if msg, err := run("docs"); err != nil || msg != "docs wasn't signed in.\n" || calls != 1 {
		t.Fatal(msg, err, calls)
	}
	if _, err := run("local"); err == nil || !strings.Contains(err.Error(), "runs a command") {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, ".mcp.json"), []byte(`{"mcpServers":{"held":{"type":"http","url":"https://docs.example/mcp"}}}`), 0600); err != nil {
		t.Fatal(err)
	}
	var original credentialDocument
	if err := json.Unmarshal(data, &original); err != nil {
		t.Fatal(err)
	}
	var held credentialEntry
	if err := json.Unmarshal(original.Servers[0], &held); err != nil {
		t.Fatal(err)
	}
	held.Name = "held"
	held.Workspace, err = filepath.EvalSymlinks(cwd)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := json.Marshal(held)
	if err != nil {
		t.Fatal(err)
	}
	doc.Servers = append(doc.Servers, entry)
	seed, err := json.Marshal(doc)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, seed, 0600); err != nil {
		t.Fatal(err)
	}
	if msg, err := run("held"); err != nil || !strings.Contains(msg, "wasn't revoked") || calls != 1 {
		t.Fatal(msg, err, calls)
	}
	if msg, err := run("held"); err != nil || msg != "held wasn't signed in.\n" {
		t.Fatal(msg, err)
	}
	broken := []byte(`{"version":99,"servers":[]}`)
	if err := os.WriteFile(path, broken, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := run("docs"); err == nil {
		t.Fatal("accepted unknown store")
	}
	if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, broken) {
		t.Fatal("unknown store overwritten")
	}
}
