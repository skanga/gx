package main

import (
	"context"
	"fmt"
	"strings"

	"gx/internal/gateway"
	"gx/internal/profile"
	"gx/internal/provider"
)

func selectProvider(ctx context.Context, storage string, client *provider.Client) error {
	if c := client.Connection; c != nil {
		id, err := profile.Model(storage, client.ConnectionID())
		if err != nil {
			return err
		}
		if id == "" && len(c.Models) > 0 {
			id = c.Models[0].ID
		}
		if id == "" {
			return client.MissingModel(storage, id)
		}
		if err := profile.SelectProvider(storage, client.Protocol, client.ConnectionID(), id); err != nil {
			return err
		}
		fmt.Printf("Provider set to %s.\n", client.Protocol)
		return nil
	}
	signedIn := false
	signIn := func(ctx context.Context) error {
		var err error
		switch client.Protocol {
		case "grok":
			err = watchLoginTerminal(ctx, loginGrok)
		case "codex":
			err = watchLoginTerminal(ctx, func(ctx context.Context) error {
				return client.Login(ctx, func(message string) { fmt.Println(message) })
			})
		default:
			return fmt.Errorf("sign-in is unavailable for %s", client.Protocol)
		}
		signedIn = err == nil
		return err
	}
	model, already, err := client.PrepareSelection(ctx, storage, defaultProvider(client.BaseURL), signIn)
	if err != nil {
		return err
	}
	if already {
		fmt.Printf("%s is already selected.\n", providerCommandName(client.Protocol))
		return nil
	}
	if err = profile.SelectProvider(storage, client.Protocol, client.ConnectionID(), model); err != nil {
		return err
	}
	if signedIn {
		fmt.Printf("Signed in with %s.\n", providerCommandName(client.Protocol))
		if client.Protocol == "grok" {
			_ = gateway.RetryGrokSignOuts(ctx)
		}
	}
	if client.Protocol == "chat" {
		fmt.Printf("Provider set to chat. Model: %s.\n", model)
	} else {
		fmt.Printf("Provider set to %s.\n", providerCommandName(client.Protocol))
	}
	return nil
}

// A new account may have a different catalog even when its provider stays selected.
func activateLogin(ctx context.Context, storage, fallback string, client *provider.Client) (string, error) {
	previous, err := profile.SelectedProvider(storage)
	if err != nil {
		return "", err
	}
	if previous == "" {
		previous = fallback
	}
	var model, notice string
	if client.Protocol == "gateway" {
		var team gateway.VercelActivation
		team, err = gateway.ActivateVercelTeam(ctx, storage, client.ConnectionID())
		model, notice = team.Model, team.PassNotice
		if err == nil && !team.PassActive {
			notice = strings.TrimSpace("AI Gateway access may still require billing or API setup for the selected account.\n" + notice)
		}
	} else {
		model, _, err = client.PrepareSelection(ctx, storage, "", nil)
		if err == nil && client.Protocol == "google" && client.Connection == nil {
			err = profile.SelectGoogleSource(storage, client.ConnectionID(), model, profile.GoogleSubscription)
		} else if err == nil {
			err = profile.SelectProvider(storage, client.Protocol, client.ConnectionID(), model)
		}
	}
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(notice + "\n" + providerSwitchNotice(previous, client.Protocol, model)), nil
}

func providerCommandName(protocol string) string {
	switch protocol {
	case "gateway":
		return "Gateway"
	case "codex":
		return "Codex"
	case "google":
		return "Google"
	case "anthropic":
		return "Claude Code"
	case "copilot":
		return "GitHub Copilot"
	case "grok":
		return "Grok"
	default:
		return protocol
	}
}

func providerSwitchNotice(previous, target, model string) string {
	if previous == target {
		return ""
	}
	name := providerCommandName(target)
	if target == "gateway" {
		name = "Vercel AI Gateway"
	}
	return fmt.Sprintf("New chats now use %s with %s. To go back, run gx provider %s.", name, gateway.SafeLine(model), gateway.SafeLine(previous))
}
