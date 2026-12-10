package main

import (
	"context"
	"fmt"

	"gx/internal/gateway"
	"gx/internal/profile"
	"gx/internal/provider"
)

func selectProvider(ctx context.Context, storage string, client *provider.Client) error {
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

func selectGatewayLogin(ctx context.Context, storage string, client *provider.Client) error {
	connection := client.ConnectionID()
	saved, err := profile.Model(storage, connection)
	if err != nil {
		return err
	}
	model, err := gateway.ModelForSource(ctx, "fx_login", saved)
	if err != nil {
		return err
	}
	if err := profile.SelectGatewaySource(storage, connection, model, "fx_login"); err != nil {
		return err
	}
	fmt.Printf("Provider set to gateway. Model: %s.\n", model)
	return nil
}
