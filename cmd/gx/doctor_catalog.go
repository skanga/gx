package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"gx/internal/gateway"
	"gx/internal/provider"
)

type catalogCheck struct {
	available, public, refused bool
	err                        error
}

func checkCatalog(ctx context.Context, c *provider.Client, model string) catalogCheck {
	var check catalogCheck
	var entries []gateway.CatalogEntry
	switch c.Protocol {
	case "gateway":
		var cat gateway.Catalog
		cat, check.refused, check.err = gateway.DiagnosticCatalog(ctx)
		entries = cat.Entries
		check.public = cat.PublicNotice != ""
	case "grok":
		entries, check.err = gateway.DiagnosticGrokCatalog(ctx)
	case "codex", "google", "copilot", "anthropic":
		var models []provider.CatalogModel
		if c.Protocol == "codex" {
			models, check.err = c.DiagnosticCodexModels(ctx)
		} else if c.Protocol == "copilot" || c.Protocol == "anthropic" {
			models, check.err = c.Models(ctx)
			if errors.Is(check.err, provider.ErrCopilotLogin) || errors.Is(check.err, provider.ErrClaudeLogin) {
				check.refused, check.err = true, nil
			}
		} else {
			models, check.public, check.err = c.ListGoogleModels(ctx)
		}
		check.available = slices.ContainsFunc(models, func(m provider.CatalogModel) bool { return m.ID == model })
		return check
	}
	check.available = slices.ContainsFunc(entries, func(m gateway.CatalogEntry) bool { return m.ID == model })
	return check
}

// Start alongside the MCP and GitHub probes. Custom providers may run a
// credential command or return static settings, so doctor leaves them alone.
func (d *diagnosis) catalogLabel(c *provider.Client) string {
	label := map[string]string{"gateway": "AI Gateway", "codex": "ChatGPT", "google": "Google", "grok": "Grok", "copilot": "GitHub Copilot", "anthropic": "Claude Code"}[c.Protocol]
	if label == "" || c.Connection != nil || d.Expired || d.Model == "" || d.Auth == "missing" || d.Auth == "unavailable" {
		return ""
	}
	return label
}
func (d *diagnosis) startCatalog(ctx context.Context, c *provider.Client) func() {
	label := d.catalogLabel(c)
	if label == "" {
		return func() {}
	}
	model := d.Model
	done := make(chan catalogCheck, 1)
	go func() {
		result := checkCatalog(ctx, c, model)
		if ctx.Err() != nil {
			result = catalogCheck{err: ctx.Err()}
		}
		done <- result
	}()
	return func() {
		var result catalogCheck
		select {
		case result = <-done:
		case <-ctx.Done():
			select {
			case result = <-done:
			default:
				result.err = ctx.Err()
			}
		}
		login := "gx login " + c.Protocol
		if c.Protocol == "gateway" {
			login = "gx login"
		}
		d.catalogResult(label, login, result)
	}
}

func (d *diagnosis) catalogResult(label, login string, result catalogCheck) {
	// Replace the local success only when the provider actually confirmed or
	// rejected the login. Otherwise distinguish a stored key from a verified one.
	const group = "Auth and model"
	var local string
	for i, c := range d.Checks {
		if c.Name == "auth" && c.Status == "ok" {
			local = c.Detail
			d.Checks = slices.Delete(d.Checks, i, i+1)
			d.OK--
			break
		}
	}
	err := result.err
	if err != nil && !errors.Is(err, gateway.CatalogError("AuthenticationRejected")) {
		if local != "" {
			d.add(group, "auth", "warn", local+"; the provider did not confirm it", "run gx doctor again once the provider check passes")
		}
		switch {
		case errors.Is(err, context.DeadlineExceeded):
			d.add(group, "provider", "fail", fmt.Sprintf("could not reach %s in %d s", label, doctorTimeout/time.Second), "check the network connection, then run gx doctor again")
		case errors.Is(err, gateway.CatalogError("RateLimited")):
			d.add(group, "provider", "warn", label+" rate-limited the check, so the credential is not confirmed", "run gx doctor again in a minute")
		case errors.Is(err, gateway.CatalogError("MalformedResponse")):
			d.add(group, "provider", "fail", label+" sent a model list gx cannot read", "run gx doctor again later")
		case errors.Is(err, gateway.CatalogError("GatewayUnavailable")), errors.Is(err, gateway.CatalogError("Unavailable")):
			d.add(group, "provider", "fail", label+" answered the check with an error", "run gx doctor again later")
		default:
			d.add(group, "provider", "fail", "could not reach "+label, "check the network connection, then run gx doctor again")
		}
		return
	}
	switch {
	case result.refused || err != nil:
		d.add(group, "auth", "fail", label+" refused the credential", login)
	case result.public:
		if label == "AI Gateway" {
			login = "gx teams"
		}
		d.add(group, "auth", "warn", label+" sent only its public model list, so the credential is not confirmed", login)
	default:
		d.add(group, "auth", "ok", label+" accepted the credential", "")
	}
	if err != nil {
		return
	}
	switch {
	case result.available:
		d.add(group, "model", "ok", d.Model+" is available", "")
	case result.public:
		d.add(group, "model", "warn", d.Model+" is not in the models gx can see", "gx models")
	default:
		d.add(group, "model", "fail", d.Model+" is not an available model", "gx models")
	}
}
