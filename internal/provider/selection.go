package provider

import (
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"time"

	"gx/internal/gateway"
	"gx/internal/profile"
)

const GatewayDefaultModel = "google/gemini-4-neon"
const tokenPassDefaultModel = "deepseek/deepseek-v4.1-flash"

// A credits reply explicitly reporting no pass overrides catalog marks for
// the same credential and endpoint during this run.
type gatewayTeam struct {
	connection string
	credential [sha256.Size]byte
}

func (client *Client) teamHasNoPass() bool {
	team := client.noTokenPass.Load()
	return team != nil && team.connection == client.ConnectionID() && team.credential == client.catalogCredential()
}

func (c *Client) passCoversPair(primary, side string) bool {
	catalog := c.currentCatalog()
	if catalog == nil || c.teamHasNoPass() {
		return false
	}
	var primaryPaid, sidePaid bool
	for id, caps := range catalog.models {
		if caps.TokenPass {
			primaryPaid = primaryPaid || strings.EqualFold(id, primary)
			sidePaid = sidePaid || strings.EqualFold(id, side)
		}
	}
	return primaryPaid && sidePaid
}

// Model replies and denials are newer evidence than a credits lookup already in flight.
func (client *Client) observeGatewayPass(team gatewayTeam, active bool) {
	client.gatewayMu.Lock()
	defer client.gatewayMu.Unlock()
	if team.credential != client.catalogCredential() || team.connection != client.ConnectionID() {
		return
	}
	client.gatewayObservations++
	if active {
		client.noTokenPass.Store(nil)
	} else {
		client.noTokenPass.Store(&team)
	}
	if client.gatewayProfile != "" {
		_ = profile.SaveTokenPass(client.gatewayProfile, gateway.CurrentTeam().ID, active)
	}
}

// GatewayStartModel refreshes the team's answer. A chosen model takes
// precedence. Only a new session without a model waits for an unknown answer.
// Cancel ctx before waiting for the background lookup at shutdown.
func (client *Client) GatewayStartModel(ctx context.Context, storage, chosen string, save bool) (string, bool) {
	if gateway.Credential() == "" {
		if chosen != "" {
			return chosen, false
		}
		return GatewayDefaultModel, false
	}
	lookup := gateway.CurrentTeam()
	team := gatewayTeam{client.ConnectionID(), client.catalogCredential()}
	remember := func(active bool) {
		if save {
			_ = profile.SaveTokenPass(storage, lookup.ID, active)
		}
	}
	active, known := profile.TokenPass(storage, lookup.ID)
	// Credits can settle while the catalog is loading. Serialize the two
	// publications so a catalog mark never overwrites the team's direct answer.
	client.gatewayMu.Lock()
	revision := client.gatewayObservations
	if save {
		client.gatewayProfile = storage
	} else {
		client.gatewayProfile = ""
	}
	client.gatewayMu.Unlock()
	var answered, fresh bool
	done := make(chan struct{})
	client.gatewayChecks.Add(1)
	go func() {
		defer client.gatewayChecks.Done()
		defer close(done)
		credits, err := lookup.Credits(ctx)
		if err != nil || credits.TokenPass == nil && !credits.NoTokenPass {
			return
		}
		client.gatewayMu.Lock()
		defer client.gatewayMu.Unlock()
		if revision != client.gatewayObservations {
			return
		}
		fresh, answered = credits.TokenPass != nil, true
		if fresh {
			client.noTokenPass.Store(nil)
		} else {
			client.noTokenPass.Store(&team)
		}
		remember(fresh)
	}()
	if chosen != "" {
		return chosen, false
	}
	if !known {
		timer := time.NewTimer(2 * time.Second)
		defer timer.Stop()
		select {
		case <-done:
		case <-ctx.Done():
			return GatewayDefaultModel, false
		case <-timer.C:
		}
		client.gatewayMu.Lock()
		active, known = fresh, answered
		client.gatewayMu.Unlock()
		if !known && ctx.Err() == nil {
			catalogCtx, stop := context.WithTimeout(ctx, 2*time.Second)
			defer stop()
			rows, _ := client.Models(catalogCtx)
			client.gatewayMu.Lock()
			if revision != client.gatewayObservations {
				active = !client.teamHasNoPass()
			} else if answered {
				active = fresh
			} else {
				for _, m := range rows {
					if m.Capabilities != nil && m.TokenPass {
						active = true
						remember(true)
						break
					}
				}
			}
			client.gatewayMu.Unlock()
		}
	}
	if active {
		return tokenPassDefaultModel, true
	}
	return GatewayDefaultModel, false
}

func (client *Client) WaitGatewayCheck() { client.gatewayChecks.Wait() }

// TrackGatewayProfile saves Token Pass observations for the active team.
func (client *Client) TrackGatewayProfile(storage string) {
	if client.Protocol == "gateway" {
		client.gatewayMu.Lock()
		client.gatewayProfile = storage
		client.gatewayMu.Unlock()
	}
}

// ApplyVercelSelection installs the chosen team and carries its credits result
// into model discovery on this client.
func (client *Client) ApplyVercelSelection(ctx context.Context, storage string, selection gateway.VercelActivation) error {
	connection := client.ConnectionID()
	if err := selection.Save(ctx, storage, connection); err != nil {
		return err
	}
	auth := gateway.LocalRequestAuth()
	if selection.DeniesPassFor(auth) {
		client.noTokenPass.Store(&gatewayTeam{connection, auth.Fingerprint()})
	}
	client.TrackGatewayProfile(storage)
	return nil
}

// PrepareGatewaySource checks the selected account before changing the active credential.
func (client *Client) PrepareGatewaySource(ctx context.Context, storage, source string) (string, error) {
	saved, err := profile.Model(storage, client.ConnectionID())
	if err != nil {
		return "", err
	}
	client.TrackGatewayProfile(storage)
	return gateway.ModelForSource(ctx, source, saved)
}

// PrepareSelection authenticates and resolves a usable model before changing preferences.
// Supplying the launch default permits reusing a saved model on the active provider.
func (client *Client) PrepareSelection(ctx context.Context, storage, defaultProvider string, login func(context.Context) error) (string, bool, error) {
	client.TrackGatewayProfile(storage)
	connection := client.ConnectionID()
	saved, err := profile.Model(storage, connection)
	if err != nil {
		return "", false, err
	}
	already := false
	if defaultProvider != "" && saved != "" {
		active, err := profile.SelectedProvider(storage)
		if err != nil {
			return "", false, err
		}
		if active == "" {
			active = defaultProvider
		}
		already = active == client.Protocol
	}
	err = client.CheckSelectionAuth(ctx)
	if login != nil && (errors.Is(err, ErrLoginRequired) || errors.Is(err, gateway.ErrGrokLoginRequired)) {
		if err = login(ctx); err == nil {
			err = client.CheckSelectionAuth(ctx)
		}
		already = false
	}
	if err != nil {
		return "", false, err
	}
	if already {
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
