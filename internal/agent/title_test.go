package agent

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unicode/utf8"

	"gx/internal/profile"
	"gx/internal/provider"
	"gx/internal/session"
)

func TestConfiguredSessionTitle(t *testing.T) {
	for _, tc := range []string{"generate", "manual rename", "disabled", "override on", "override off", "workspace off", "workspace on", "slow", "unsanitizable", "refused", "editor grace", "editor timeout"} {
		t.Run(tc, func(t *testing.T) {
			a, store := newTestAgent(t, "auto")
			a.Profile = store
			if strings.HasPrefix(tc, "editor ") {
				a.HookSurface = "acp"
			}
			disabled := tc == "disabled" || tc == "override off" || tc == "workspace off"
			if tc == "workspace off" || tc == "workspace on" {
				enabled := tc == "workspace on"
				doc, err := json.Marshal(map[string]any{"session_titles": !enabled, "workspaces": map[string]any{a.Workspace.Root: map[string]bool{"session_titles": enabled}}})
				if err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(store, profile.SettingsFile), doc, 0600); err != nil {
					t.Fatal(err)
				}
			}
			if tc == "override on" || tc == "override off" {
				enabled := tc == "override on"
				a.SessionTitles = &enabled
			}
			if tc == "disabled" || tc == "override on" {
				off := false
				if _, err := profile.SetJSONBoolSetting(store, profile.SessionTitles, &off); err != nil {
					t.Fatal(err)
				}
			}
			var calls atomic.Int32
			started := make(chan struct{})
			answerSent := make(chan struct{})
			signalAnswer := sync.OnceFunc(func() { close(answerSent) })
			c := &provider.Client{Model: "coding", Connection: &profile.ModProvider{Name: "local", Protocol: "openai-chat-completions", BaseURL: "http://localhost/v1", TitleModel: "short"}}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			c.HTTP = &http.Client{Transport: visionTransport(func(r *http.Request) (*http.Response, error) {
				var req struct {
					Model    string
					Limit    int `json:"max_tokens"`
					Tools    []json.RawMessage
					Messages []struct{ Role, Content string }
				}
				if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
					return nil, err
				}
				if req.Model == "short" {
					if calls.Add(1) == 1 {
						close(started)
					}
					if len(req.Messages) != 2 || req.Messages[0].Role != "system" || req.Messages[1].Role != "user" || len(req.Messages[1].Content) > 2048 || !utf8.ValidString(req.Messages[1].Content) || len(req.Tools) > 0 || req.Limit != 128 {
						t.Errorf("invalid title request %+v", req)
					}
					if got := a.Session.TitleReport(true).Generation; got.Status != "running" || got.Model != "short" || got.ElapsedMS == nil {
						t.Errorf("unexpected running title: %+v", got)
					}
					switch tc {
					case "editor grace":
						<-answerSent
						select {
						case <-time.After(80 * time.Millisecond):
						case <-r.Context().Done():
							return nil, r.Context().Err()
						}
					case "editor timeout":
						<-r.Context().Done()
						return nil, r.Context().Err()
					case "unsanitizable":
						return chatReply("  `  ", nil), nil
					case "refused":
						return nil, syscall.ECONNREFUSED
					case "slow":
						<-r.Context().Done()
						return nil, r.Context().Err()
					case "manual rename":
						if _, _, err := a.Session.Rename("My title"); err != nil {
							return nil, err
						}
					}
					return chatReply(" \"Fix renderer crash\"\nMore text", nil), nil
				}
				if !disabled {
					select {
					case <-started:
					case <-ctx.Done():
						return nil, ctx.Err()
					}
					if tc == "refused" || tc == "unsanitizable" {
						for a.Session.TitleReport(true).Generation.Status == "running" {
							select {
							case <-ctx.Done():
								return nil, ctx.Err()
							case <-time.After(time.Millisecond):
							}
						}
					}
					if tc == "generate" || tc == "manual rename" {
						for a.Session.CurrentTitle() != "Fix renderer crash" && a.Session.CurrentTitle() != "My title" {
							select {
							case <-ctx.Done():
								return nil, ctx.Err()
							case <-time.After(time.Millisecond):
							}
						}
					}
				}
				signalAnswer()
				return chatReply("answer", nil), nil
			})}
			a.Provider = c
			prompt := "Fix the renderer " + strings.Repeat("界", 1000)
			if err := a.Run(ctx, prompt); err != nil {
				t.Fatal(err)
			}
			want := "Fix renderer crash"
			switch tc {
			case "manual rename":
				want = "My title"
			case "editor timeout", "refused", "unsanitizable", "slow", "disabled", "override off", "workspace off":
				want = a.Session.CurrentTitle()
				if !strings.HasPrefix(want, "Fix the renderer ") {
					t.Fatal(want)
				}
			}
			generation := a.Session.TitleReport(!disabled).Generation
			wantStatus, wantReason := "installed", ""
			switch {
			case disabled:
				wantStatus = "none"
			case tc == "slow" || tc == "editor timeout":
				wantStatus, wantReason = "failed", "cancelled"
			case tc == "manual rename":
				wantStatus, wantReason = "dropped", "user_title_present"
			case tc == "unsanitizable":
				wantStatus, wantReason = "failed", "unsanitizable"
			case tc == "refused":
				wantStatus, wantReason = "failed", "transport_error"
			}
			if generation.Status != wantStatus || generation.Reason != wantReason || tc == "refused" && generation.Detail != "ConnectionRefused" || !disabled && (generation.Session != a.Session.ID() || generation.ElapsedMS == nil) {
				t.Fatalf("title generation %+v", generation)
			}
			if err := a.Run(ctx, "second prompt"); err != nil {
				t.Fatal(err)
			}
			if calls.Load() != 1 && !disabled || calls.Load() != 0 && disabled {
				t.Fatal(calls.Load())
			}
			page, err := session.SavedPage(store, a.Workspace.Root, false, 10, "")
			if err != nil || len(page.Sessions) != 1 || page.Sessions[0].Title != want {
				t.Fatal(page, err)
			}
		})
	}
}

func TestInteractiveTitleBelongsToOpenSession(t *testing.T) {
	for _, end := range []string{"close", "rename"} {
		t.Run(end, func(t *testing.T) {
			a, _ := newTestAgent(t, "auto")
			a.HookSurface = "interactive"
			started, release := make(chan struct{}), make(chan struct{})
			var calls atomic.Int32
			client := &provider.Client{Model: "main", Connection: &profile.ModProvider{Name: "local", Protocol: "openai-chat-completions", BaseURL: "http://localhost/v1", TitleModel: "title"}}
			client.HTTP = &http.Client{Transport: visionTransport(func(r *http.Request) (*http.Response, error) {
				calls.Add(1)
				close(started)
				select {
				case <-r.Context().Done():
					return nil, r.Context().Err()
				case <-release:
					return chatReply("Generated title", nil), nil
				}
			})}
			a.Provider = client
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if finish := a.startTitle(ctx, "First prompt", false); finish != nil {
				t.Fatal("interactive turn owns the title task")
			}
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("title request did not start")
			}
			cancel()
			client.BaseURL = "http://changed.invalid"
			if end == "close" {
				if err := a.Session.Close(); err != nil {
					t.Fatal(err)
				}
				got := a.Session.TitleReport(true)
				if got.Generation.Reason != "cancelled" || got.Title != "" {
					t.Fatal(got)
				}
			} else {
				if _, _, err := a.Session.Rename("Manual title"); err != nil {
					t.Fatal(err)
				}
				close(release)
				for deadline := time.Now().Add(3 * time.Second); ; {
					got := a.Session.TitleReport(true)
					if got.Generation.Status != "running" {
						if got.Generation.Reason != "user_title_present" || got.Title != "Manual title" {
							t.Fatal(got)
						}
						break
					}
					if time.Now().After(deadline) {
						t.Fatal("title task did not finish")
					}
					time.Sleep(time.Millisecond)
				}
			}
			if calls.Load() != 1 {
				t.Fatal(calls.Load())
			}
		})
	}
}
