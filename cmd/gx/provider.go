package main

import (
	"context"
	"fmt"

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

// A newly signed-in account can have a different catalog even on the same provider.
func selectSubscriptionLogin(ctx context.Context, storage string, client *provider.Client) error {
	model, _, err := client.PrepareSelection(ctx, storage, false, nil)
	if err != nil {
		return err
	}
	return profile.SelectProvider(storage, client.Protocol, client.ConnectionID(), model)
}

func selectGatewayLogin(ctx context.Context, storage string, client *provider.Client) error {
	model, err := client.PrepareGatewaySource(ctx, storage, "fx_login")
	if err != nil {
		return err
	}
	if err := profile.SelectGatewaySource(storage, client.ConnectionID(), model, "fx_login"); err != nil {
		return err
	}
	fmt.Printf("Provider set to gateway. Model: %s.\n", model)
	return nil
}
