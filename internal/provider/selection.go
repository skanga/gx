package provider

import (
	"context"
	"crypto/sha256"
	"errors"
	"time"

	"gx/internal/gateway"

	"gx/internal/profile"
)

const gatewayDefaultModel = "google/gemini-4-neon"
const tokenPassDefaultModel = "deepseek/deepseek-v4.1-flash"

// A credits reply explicitly reporting no pass overrides catalog marks for
// the same credential and endpoint during this run.
type gatewayTeam struct {
	connection string
	credential [sha256.Size]byte
}

// GatewayStartModel is used only when the launch, session and profile have
// supplied no model. A resumed conversation never triggers a Token Pass switch.
func (client *Client) GatewayStartModel(ctx context.Context, resumed bool) (string, bool) {
	if resumed || gateway.Credential() == "" {
		return gatewayDefaultModel, false
	}
	check, cancel := context.WithTimeout(ctx, 2*time.Second)
	team := gatewayTeam{client.ConnectionID(), client.catalogCredential()}
	credits, err := gateway.FetchCredits(check)
	cancel()
	if err == nil {
		if credits.TokenPass != nil {
			client.noTokenPass.Store(nil)
			return tokenPassDefaultModel, true
		}
		if credits.NoTokenPass {
			client.noTokenPass.Store(&team)
			return gatewayDefaultModel, false
		}
	}
	if ctx.Err() == nil {
		lookup, stop := context.WithTimeout(ctx, 2*time.Second)
		defer stop()
		rows, _ := client.Models(lookup)
		for _, m := range rows {
			if m.Capabilities != nil && m.TokenPass {
				return tokenPassDefaultModel, true
			}
		}
	}
	return gatewayDefaultModel, false
}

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
