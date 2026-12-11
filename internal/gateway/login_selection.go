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

type VercelActivation struct {
	Model, PassNotice string
	PassActive        bool
}

// ActivateVercelTeam checks the selected Vercel team's private catalog and credits
// with the same login, even if a different credential is the current default.
func ActivateVercelTeam(ctx context.Context, storage, connection string) (VercelActivation, error) {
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
	timer := time.NewTimer(1500 * time.Millisecond)
	defer timer.Stop()
	select {
	case credits = <-result:
	case <-timer.C:
	case <-ctx.Done():
	}
	if err := ctx.Err(); err != nil {
		return VercelActivation{}, err
	}
	path, err := loginPath()
	if err != nil {
		return VercelActivation{}, err
	}
	lock, err := filelock.ForPath(ctx, path)
	if err != nil {
		return VercelActivation{}, err
	}
	defer lock.Close()
	latest, err := readLogin(path)
	if err != nil || latest.ID != auth.loginID || latest.TeamID != auth.Team {
		return VercelActivation{}, errors.New("Vercel login or team changed during activation")
	}
	if err := profile.SelectGatewaySource(storage, connection, model, "fx_login"); err != nil {
		return VercelActivation{}, err
	}
	marked := false
	for _, entry := range catalog.Entries {
		if entry.TokenPass {
			marked = true
			break
		}
	}
	active := credits.TokenPass != nil || marked && !credits.NoTokenPass
	if active || credits.NoTokenPass {
		_ = profile.SaveTokenPass(storage, teamLookup(origin, auth).ID, active)
	}
	return VercelActivation{Model: model, PassActive: active, PassNotice: passNotice(credits, active)}, nil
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
		return "Get $150 of tokens for $30 with Vercel Token Pass (https://vercel.com/get/token-pass)."
	}
	return ""
}
