package gateway

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"gx/internal/filelock"
	"gx/internal/profile"
)

const teamCreditsWait = 1500 * time.Millisecond

type VercelActivation struct {
	Model, PassNotice         string
	PassActive                bool
	passKnown                 bool
	loginID, teamID, cacheKey string
}

// ActivateVercelTeam checks the selected Vercel team's private catalog and credits
// with the same login, even if a different credential is the current default.
func ActivateVercelTeam(ctx context.Context, storage, connection string) (VercelActivation, error) {
	selection, err := PrepareVercelTeam(ctx, storage, connection)
	if err == nil {
		err = selection.Save(ctx, storage, connection)
	}
	if err != nil {
		return VercelActivation{}, err
	}
	return selection, nil
}

// PrepareVercelTeam validates the signed-in team's catalog before activation.
func PrepareVercelTeam(ctx context.Context, storage, connection string) (VercelActivation, error) {
	preferred, err := profile.Model(storage, connection)
	if err != nil {
		return VercelActivation{}, err
	}
	auth, err := catalogCredentialForSource(ctx, "fx_login")
	if err != nil {
		return VercelActivation{}, err
	}
	origin, err := Origin()
	if err != nil {
		return VercelActivation{}, err
	}
	check, cancel := context.WithCancel(ctx)
	result := make(chan Credits, 1)
	defer func() {
		cancel()
		// Join the lookup on catalog failure and on timeout.
		for range result {
		}
	}()
	go func() {
		defer close(result)
		credits, _ := fetchCredits(check, origin, auth.Key, auth.Team)
		result <- credits
	}()
	catalog, err := catalogFor(ctx, auth, false)
	if err != nil {
		return VercelActivation{}, err
	}
	model, err := catalog.selectModel(preferred)
	if err != nil {
		return VercelActivation{}, err
	}
	var credits Credits
	timer := time.NewTimer(teamCreditsWait)
	defer timer.Stop()
	select {
	case credits = <-result:
	case <-timer.C:
	case <-ctx.Done():
	}
	if err := ctx.Err(); err != nil {
		return VercelActivation{}, err
	}
	return vercelActivation(model, origin, auth, credits, catalog.hasPassMarks()), nil
}

func (catalog Catalog) hasPassMarks() bool {
	for _, entry := range catalog.Entries {
		if entry.TokenPass {
			return true
		}
	}
	return false
}

func vercelActivation(model, origin string, auth RequestAuth, credits Credits, marked bool) VercelActivation {
	active := credits.TokenPass != nil || marked && !credits.NoTokenPass
	return VercelActivation{
		Model: model, PassActive: active, PassNotice: passNotice(credits, active),
		passKnown: active || credits.NoTokenPass, loginID: auth.loginID, teamID: auth.Team, cacheKey: teamLookup(origin, auth).ID,
	}
}

// Save checks that the login still owns the selected team before publishing its model and pass.
func (v VercelActivation) Save(ctx context.Context, storage, connection string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	path, err := loginPath()
	if err != nil {
		return err
	}
	lock, err := filelock.ForPath(ctx, path)
	if err != nil {
		return err
	}
	defer lock.Close()
	latest, err := readLogin(path)
	if err != nil || latest.ID != v.loginID || latest.TeamID != v.teamID {
		return errors.New("Vercel login or team changed during activation")
	}
	if err := profile.SelectGatewaySource(storage, connection, v.Model, "fx_login"); err != nil {
		return err
	}
	if v.passKnown {
		_ = profile.SaveTokenPass(storage, v.cacheKey, v.PassActive)
	}
	return nil
}

// DeniesPassFor reports a fresh negative credits result for this login and team.
func (v VercelActivation) DeniesPassFor(auth RequestAuth) bool {
	return v.passKnown && !v.PassActive && auth.loginID == v.loginID && auth.Team == v.teamID
}

const passURL = "https://vercel.com/get/token-pass"
const passOffer = "Get $150 of tokens for $30 with Vercel Token Pass (" + passURL + ")."

// TerminalPassNotice renders the fixed purchase link for the interactive picker.
func (v VercelActivation) TerminalPassNotice() string {
	if v.PassNotice == passOffer {
		return "Get $150 of tokens for $30 with \x1b]8;;" + passURL + "\x1b\\Vercel Token Pass\x1b]8;;\x1b\\."
	}
	return v.PassNotice
}

func passNotice(credits Credits, active bool) string {
	if active {
		if pass := credits.TokenPass; pass != nil && pass.Remaining != nil {
			raw := *pass.Remaining
			if len(raw) <= 32 && amount.MatchString(raw) && !strings.HasPrefix(raw, "-") {
				if dollars, err := strconv.ParseFloat(raw, 64); err == nil && dollars < 1e12 {
					return fmt.Sprintf("Vercel Token Pass is active ($%.2f remaining).", dollars)
				}
			}
		}
		return "Vercel Token Pass is active."
	}
	if credits.NoTokenPass {
		return passOffer
	}
	return ""
}
