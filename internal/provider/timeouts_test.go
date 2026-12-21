package provider

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"gx/internal/model"
	"gx/internal/profile"
)

func timedConnection(limits profile.ConnectionTimeouts) *Client {
	return &Client{Model: "test", Connection: &profile.ModProvider{Name: "local", Protocol: "openai-chat-completions", BaseURL: "http://localhost/v1", Timeouts: limits}}
}

func TestConfiguredConnectTimeout(t *testing.T) {
	c := timedConnection(profile.ConnectionTimeouts{ConnectMS: 40, FirstResponseMS: 1000})
	release := make(chan struct{})
	defer close(release)
	c.HTTP = &http.Client{Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
		select {
		case <-release:
			return nil, context.Canceled
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}}}
	_, err := c.Turn(context.Background(), []model.Message{{Role: "user", Content: "go"}}, nil, nil)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "connect_ms") {
		t.Fatal(err)
	}
}

func TestConfiguredResponseTimeouts(t *testing.T) {
	for _, tc := range []struct {
		name, phase                string
		headers, partial, progress bool
	}{
		{"headers", "first_response_ms", false, false, false},
		{"first event", "stall_ms", true, false, false},
		{"incomplete event and keepalives", "stall_ms", true, true, false},
		{"complete events extend stall window", "", true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := timedConnection(profile.ConnectionTimeouts{ConnectMS: 1000, FirstResponseMS: 150, StallMS: 100})
			c.HTTP = localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				io.Copy(io.Discard, r.Body)
				if !tc.headers {
					<-r.Context().Done()
					return
				}
				w.Header().Set("Content-Type", "text/event-stream")
				w.(http.Flusher).Flush()
				for i := range 5 {
					select {
					case <-r.Context().Done():
						return
					case <-time.After(30 * time.Millisecond):
					}
					switch {
					case tc.progress:
						io.WriteString(w, events(`{"choices":[{"delta":{"content":"x"}}]}`))
					case tc.partial:
						if i == 0 {
							io.WriteString(w, ": heartbeat\n\ndata: {\n")
						}
						// Do not send a blank line after an unfinished data field.
						if _, err := io.WriteString(w, strings.Repeat("a", 8)); err != nil {
							return
						}
					default:
						continue
					}
					w.(http.Flusher).Flush()
				}
				if tc.progress {
					io.WriteString(w, events(chatStop, "[DONE]"))
					return
				}
				<-r.Context().Done()
			}))
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			reply, err := c.Turn(ctx, []model.Message{{Role: "user", Content: "go"}}, nil, nil)
			if tc.phase == "" {
				if err != nil || reply.Content != "xxxxx" {
					t.Fatal(reply, err)
				}
				return
			}
			if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), tc.phase) {
				t.Fatal(err)
			}
		})
	}
}

func TestConfiguredCatalogHonorsFirstResponseBound(t *testing.T) {
	c := timedConnection(profile.ConnectionTimeouts{FirstResponseMS: 50})
	c.Connection.FetchModels = true
	c.HTTP = localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"data":[`)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	_, err := c.Models(context.Background())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
	c.Connection.Models = []profile.ConnectionModel{{ID: "declared"}}
	rows, err := c.PickerModels(context.Background())
	if err != nil || len(rows) != 1 || rows[0].ID != "declared" {
		t.Fatalf("catalog fallback: rows=%v err=%v", rows, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.PickerModels(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled picker: %v", err)
	}
}

func TestCatalogDeadlineWhileCredentialRefreshIsBusy(t *testing.T) {
	c := timedConnection(profile.ConnectionTimeouts{FirstResponseMS: 20})
	c.Connection.FetchModels = true
	c.Connection.Command = []string{"unused"}
	c.helperLoading = make(chan struct{})
	defer close(c.helperLoading)
	_, err := c.Models(context.Background())
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatal(err)
	}
}

func TestCallerCancelsConfiguredStream(t *testing.T) {
	c := timedConnection(profile.ConnectionTimeouts{StallMS: 1000})
	started := make(chan struct{})
	c.HTTP = localServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		io.WriteString(w, events(`{"choices":[{"delta":{"content":"received"}}]}`))
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		close(started)
	}))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, err := c.Turn(ctx, []model.Message{{Role: "user", Content: "hi"}}, nil, func(string) { cancel() })
	if !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	select {
	case <-started:
	case <-time.After(2 * time.Second):
		t.Fatal("server did not observe cancellation")
	}
}
