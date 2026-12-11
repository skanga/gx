package agent

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"gx/internal/profile"
	"gx/internal/provider"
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
	background := a.HookSurface == "interactive" && a.parentAgent == nil
	owner := ctx
	if background {
		// Turn-scoped stream callbacks and cancellation end with the main reply.
		owner = context.Background()
		if client, ok := p.(*provider.Client); ok {
			p = client.TitleConnection()
		}
	}
	titleCtx, cancel := context.WithTimeout(owner, 15*time.Second)
	done := make(chan struct{})
	if !s.BeginTitleGeneration(name, cancel, done) {
		cancel()
		return nil
	}
	go func() {
		defer close(done)
		defer cancel()
		raw, err := p.GenerateTitle(titleCtx, name, excerpt)
		reason, detail := titleFailure(err, titleCtx.Err())
		s.FinishTitleGeneration(raw, reason, detail)
	}()
	if background {
		return nil
	}
	return func() {
		// ACP sends the session metadata after the turn. Give a pending title
		// the same short grace as fx, unless the editor already cancelled.
		if a.HookSurface == "acp" && a.parentAgent == nil {
			select {
			case <-done:
				return
			case <-ctx.Done():
			case <-time.After(2 * time.Second):
			}
		}
		cancel()
		<-done
	}
}

func titleFailure(err, contextErr error) (reason, detail string) {
	switch {
	case errors.Is(contextErr, context.Canceled), errors.Is(err, context.Canceled):
		return "cancelled", ""
	case errors.Is(contextErr, context.DeadlineExceeded), errors.Is(err, context.DeadlineExceeded):
		return "transport_error", "Timeout"
	case err == nil:
		return "", ""
	}
	var transport provider.TransportError
	if errors.As(err, &transport) {
		return "transport_error", transport.Code
	}
	var classified interface{ FailureKind() string }
	if errors.As(err, &classified) {
		return "provider_failure", classified.FailureKind()
	}
	return "provider_failure", ""
}
