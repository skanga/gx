package main

import (
	"context"
	"fmt"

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
	var model string
	if client.Protocol == "gateway" {
		model, err = client.PrepareGatewaySource(ctx, storage, "fx_login")
		if err == nil {
			err = profile.SelectGatewaySource(storage, client.ConnectionID(), model, "fx_login")
		}
	} else {
		model, _, err = client.PrepareSelection(ctx, storage, false, nil)
		if err == nil && client.Protocol == "google" && client.Connection == nil {
			err = profile.SelectGoogleSource(storage, client.ConnectionID(), model, profile.GoogleSubscription)
		} else if err == nil {
			err = profile.SelectProvider(storage, client.Protocol, client.ConnectionID(), model)
		}
	}
	if err != nil || previous == client.Protocol {
		return "", err
	}
	names := map[string]string{"codex": "Codex", "grok": "Grok", "google": "Google", "gateway": "Vercel AI Gateway"}
	return fmt.Sprintf("New chats now use %s with %s. To go back, run gx provider %s.", names[client.Protocol], gateway.SafeLine(model), gateway.SafeLine(previous)), nil
}
