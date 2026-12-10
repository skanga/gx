package agent

import (
	"context"
	"strings"
	"time"
	"unicode/utf8"

	"gx/internal/profile"
)

type titleProvider interface {
	TitleModel() string
	GenerateTitle(context.Context, string, string) (string, error)
}

func (a *Agent) startTitle(ctx context.Context, prompt string, hasImages bool) func() {
	p, ok := a.Provider.(titleProvider)
	if !ok {
		return nil
	}
	name := p.TitleModel()
	if name == "" {
		return nil
	}
	if a.SessionTitles != nil {
		if !*a.SessionTitles {
			return nil
		}
	} else if a.Profile != "" {
		enabled, err := profile.WorkspacePreferenceEnabled(a.Profile, a.Workspace.LaunchDirectory, profile.SessionTitles)
		if !enabled || err != nil {
			return nil
		}
	}
	excerpt := strings.Trim(prompt, " \t\r\n")
	if excerpt == "" || !utf8.ValidString(excerpt) || strings.HasPrefix(excerpt, "/") && !strings.ContainsAny(excerpt, " \t\r\n") {
		return nil
	}
	if len(excerpt) > 2048 {
		end := 2048
		for !utf8.RuneStart(excerpt[end]) {
			end--
		}
		excerpt = excerpt[:end]
	}
	if hasImages {
		if route, ok := a.Provider.(interface{ CanRoutePromptImages(context.Context) bool }); ok && !route.CanRoutePromptImages(ctx) {
			return nil
		}
	}
	s := a.Session
	titleCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer cancel()
		raw, err := p.GenerateTitle(titleCtx, name, excerpt)
		if err == nil && titleCtx.Err() == nil {
			_ = s.InstallGeneratedTitle(raw)
		}
	}()
	return func() { cancel(); <-done }
}
