package main

import (
	"context"
	"fmt"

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
