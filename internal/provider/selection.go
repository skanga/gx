package provider

import (
	"context"
	"errors"

	"gx/internal/profile"
)

// PrepareSelection authenticates and resolves a usable model before changing any preferences.
func (client *Client) PrepareSelection(ctx context.Context, storage string, reuse bool, present func(string)) (string, bool, error) {
	connection := client.ConnectionID()
	saved, err := profile.Model(storage, connection)
	if err != nil {
		return "", false, err
	}
	active, err := profile.SelectedProvider(storage)
	if err != nil {
		return "", false, err
	}
	err = client.CheckSelectionAuth(ctx)
	if errors.Is(err, ErrLoginRequired) {
		err = client.Login(ctx, present)
	}
	if err != nil {
		return "", false, err
	}
	if reuse && active == client.Protocol && saved != "" {
		return saved, true, nil
	}
	catalog, err := client.Models(ctx)
	if err != nil {
		return "", false, err
	}
	if len(catalog) == 0 {
		return "", false, errors.New("target model catalog is empty")
	}
	model := catalog[0].ID
	for _, entry := range catalog {
		if entry.ID == saved {
			model = saved
			break
		}
	}
	return model, false, nil
}
