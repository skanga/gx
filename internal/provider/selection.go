package provider

import (
	"context"
	"crypto/sha256"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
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

type gatewayPassState struct {
	mu           sync.Mutex
	denied       atomic.Pointer[gatewayTeam]
	observations uint64
	profile      string
}

func (client *Client) passState() *gatewayPassState {
	if client.sharedPass != nil {
		return client.sharedPass
	}
	return &client.localPass
}

func (client *Client) teamHasNoPass() bool {
	team := client.passState().denied.Load()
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
	state := client.passState()
	state.mu.Lock()
	defer state.mu.Unlock()
	if team.credential != client.catalogCredential() || team.connection != client.ConnectionID() {
		return
	}
	state.observations++
	if active {
		client.passState().denied.Store(nil)
	} else {
		client.passState().denied.Store(&team)
	}
	if state.profile != "" {
		_ = profile.SaveTokenPass(state.profile, gateway.CurrentTeam().ID, active)
	}
}

// GatewayStartup shares one team lookup across editor requests. Its wait
// allowance begins at initialization, even if the editor opens a session later.
type GatewayStartup struct {
	state    *gatewayPassState
	team     gatewayTeam
	deadline time.Time
	done     <-chan struct{}
	answer   func([]CatalogModel) (bool, bool)
}

func (check *GatewayStartup) Begin(ctx context.Context, client *Client, storage string, save bool) {
	if gateway.Credential() == "" {
		return
	}
	state := client.passState()
	check.state = state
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
	state.mu.Lock()
	revision := state.observations
	if save {
		state.profile = storage
	} else {
		state.profile = ""
	}
	state.mu.Unlock()
	var answered, fresh bool
	deadline := time.Now().Add(2 * time.Second)
	done := make(chan struct{})
	client.gatewayChecks.Add(1)
	go func() {
		defer client.gatewayChecks.Done()
		defer close(done)
		credits, err := lookup.Credits(ctx)
		if err != nil || credits.TokenPass == nil && !credits.NoTokenPass {
			return
		}
		state.mu.Lock()
		defer state.mu.Unlock()
		if revision != state.observations {
			return
		}
		fresh, answered = credits.TokenPass != nil, true
		if fresh {
			client.passState().denied.Store(nil)
		} else {
			client.passState().denied.Store(&team)
		}
		remember(fresh)
	}()
	check.team, check.done, check.deadline = team, done, deadline
	check.answer = func(rows []CatalogModel) (bool, bool) {
		state.mu.Lock()
		defer state.mu.Unlock()
		if revision != state.observations {
			return !client.teamHasNoPass(), true
		}
		if answered {
			return fresh, true
		}
		if !active {
			for _, row := range rows {
				if row.Capabilities != nil && row.TokenPass {
					active, known = true, true
					remember(true)
					break
				}
			}
		}
		return active, known
	}
}

// Attach shares the startup lookup with a newly created editor client for the same team.
func (check *GatewayStartup) Attach(client *Client) {
	if check.state == nil || client == nil || client.Protocol != "gateway" || client.Connection != nil || client.passState() == check.state {
		return
	}
	if check.team.connection == client.ConnectionID() && check.team.credential == client.catalogCredential() {
		client.sharedPass = check.state
	}
}

func (check *GatewayStartup) Wait() {
	if check != nil && check.done != nil {
		<-check.done
	}
}

// EditorModel consumes the catalog already loaded for the editor's options.
func (check *GatewayStartup) EditorModel(ctx context.Context, client *Client, rows []CatalogModel) (string, bool) {
	if check == nil || check.answer == nil || check.team.connection != client.ConnectionID() || check.team.credential != client.catalogCredential() {
		return GatewayDefaultModel, false
	}
	return check.resolve(ctx, rows, nil)
}

func (check *GatewayStartup) resolve(ctx context.Context, rows []CatalogModel, fetch *Client) (string, bool) {
	active, known := check.answer(rows)
	if !known {
		timer := time.NewTimer(time.Until(check.deadline))
		defer timer.Stop()
		select {
		case <-check.done:
		case <-ctx.Done():
			return GatewayDefaultModel, false
		case <-timer.C:
		}
		active, known = check.answer(nil)
		if !known && fetch != nil && ctx.Err() == nil {
			catalogCtx, stop := context.WithTimeout(ctx, 2*time.Second)
			defer stop()
			catalog, _ := fetch.Models(catalogCtx)
			active, _ = check.answer(catalog)
		}
	}
	if active {
		return tokenPassDefaultModel, true
	}
	return GatewayDefaultModel, false
}

// GatewayStartModel refreshes the team's answer. A chosen model takes
// precedence. Only a new session without a model waits for an unknown answer.
// Cancel ctx before waiting for the background lookup at shutdown.
func (client *Client) GatewayStartModel(ctx context.Context, storage, chosen string, save bool) (string, bool) {
	var check GatewayStartup
	check.Begin(ctx, client, storage, save)
	if chosen != "" {
		return chosen, false
	}
	if check.answer == nil {
		return GatewayDefaultModel, false
	}
	return check.resolve(ctx, nil, client)
}

func (client *Client) WaitGatewayCheck() { client.gatewayChecks.Wait() }

// TrackGatewayProfile saves Token Pass observations for the active team.
func (client *Client) TrackGatewayProfile(storage string) {
	if client.Protocol == "gateway" {
		state := client.passState()
		state.mu.Lock()
		state.profile = storage
		state.mu.Unlock()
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
		client.passState().denied.Store(&gatewayTeam{connection, auth.Fingerprint()})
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
