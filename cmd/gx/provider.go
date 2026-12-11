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
	model, already, err := client.PrepareSelection(ctx, storage, true, func(message string) { fmt.Println(message) })
	if err != nil {
		return err
	}
	if already {
		fmt.Printf("Provider %s is already selected.\n", client.Protocol)
		return nil
	}
	if err = profile.SelectProvider(storage, client.Protocol, client.ConnectionID(), model); err != nil {
		return err
	}
	fmt.Printf("Provider set to %s. Model: %s.\n", client.Protocol, model)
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
		model, _, err = client.PrepareSelection(ctx, storage, false, nil)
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

func providerSwitchNotice(previous, target, model string) string {
	if previous == target {
		return ""
	}
	names := map[string]string{"codex": "Codex", "grok": "Grok", "google": "Google", "gateway": "Vercel AI Gateway"}
	return fmt.Sprintf("New chats now use %s with %s. To go back, run gx provider %s.", names[target], gateway.SafeLine(model), gateway.SafeLine(previous))
}
