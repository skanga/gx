package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// Keep the CLI's real HTTP transport and replace only the final socket dial.
func TestAskViaAllProxy(t *testing.T) {
	if os.Getenv("GX_TEST_PROXY_DIAL") == "1" {
		tr := http.DefaultTransport.(*http.Transport).Clone()
		tr.DialContext = func(_ context.Context, _, address string) (net.Conn, error) {
			if address != "proxy.invalid:8080" {
				return nil, fmt.Errorf("unexpected dial %q", address)
			}
			client, peer := net.Pipe()
			go func() {
				defer peer.Close()
				peer.SetDeadline(time.Now().Add(5 * time.Second))
				req, err := http.ReadRequest(bufio.NewReader(peer))
				if err != nil || req.RequestURI != "http://provider.invalid/v1/chat/completions" || req.Header.Get("Proxy-Authorization") != "Basic dUB4OnA6" {
					io.WriteString(peer, "HTTP/1.1 400 Bad Request\r\nContent-Length: 0\r\n\r\n")
					return
				}
				io.Copy(io.Discard, req.Body)
				req.Body.Close()
				io.WriteString(peer, "HTTP/1.1 200 OK\r\nContent-Type: text/event-stream\r\nConnection: close\r\n\r\n"+`data: {"choices":[{"delta":{"content":"local proxy ok"},"finish_reason":"stop"}]}

data: [DONE]

`)
			}()
			return client, nil
		}
		http.DefaultTransport = tr
		os.Args = []string{"gx", "ask", "--provider", "chat", "--model", "fixture", "--json", "--no-save", "hello"}
		main()
		os.Exit(0)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAskViaAllProxy$")
	cmd.Dir = t.TempDir()
	cmd.Env = append(os.Environ(), "GX_TEST_PROXY_DIAL=1", "GX_HOME="+t.TempDir(), "GX_API_KEY=fixture", "GX_BASE_URL=http://provider.invalid/v1", "GX_GATEWAY_BASE_URL=", "http_proxy=", "HTTP_PROXY=", "https_proxy=", "HTTPS_PROXY=", "all_proxy=", "ALL_PROXY=http://u%40x:p%3A@proxy.invalid:8080", "no_proxy=", "NO_PROXY=", "REQUEST_METHOD=")
	var stderr strings.Builder
	cmd.Stderr = &stderr
	raw, err := cmd.Output()
	var result askResult
	if err != nil || json.Unmarshal(raw, &result) != nil || result.Final != "local proxy ok" {
		t.Fatalf("%v %.180s %.180s", err, stderr.String(), raw)
	}
}
