package gateway

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"
)

type teamCheck struct {
	models    []string
	passMarks bool
	err       error
	busy      bool
	status    int
}

func (t LoginTeam) AccessLabel() string {
	switch {
	case t.Limited && t.SAML.Enforced:
		return "needs SSO sign-in"
	case t.Limited:
		return "needs sign-in"
	case t.check.busy:
		return "AI Gateway busy"
	case t.check.status == 401:
		return "no access (HTTP 401)"
	case t.check.status == 403:
		return "no access"
	case t.check.err != nil:
		return "refused by AI Gateway"
	case t.check.models != nil && len(t.check.models) == 0:
		return "no models"
	default:
		return ""
	}
}
func (t LoginTeam) Refused() bool {
	return !t.Limited && !t.check.busy && (t.check.err != nil || t.check.models != nil && len(t.check.models) == 0)
}

func checkTeam(ctx context.Context, token, id string) teamCheck {
	var result teamCheck
	for attempt := 0; attempt < 2; attempt++ {
		catalog, err := catalogFor(ctx, RequestAuth{Key: token, Team: id}, false)
		if ctx.Err() != nil {
			return teamCheck{}
		}
		if err == nil {
			ids := make([]string, 0, len(catalog.Entries))
			for _, m := range catalog.PickerEntries() {
				ids = append(ids, m.ID)
			}
			return teamCheck{models: ids, passMarks: catalog.hasPassMarks()}
		}
		var httpFailure catalogHTTPError
		errors.As(err, &httpFailure)
		result = teamCheck{err: err, status: httpFailure.status}
		result.busy = httpFailure.status == 429 || (httpFailure.status >= 500 && httpFailure.status < 600) || errors.Is(err, CatalogError("TransportFailure")) || errors.Is(err, CatalogError("MalformedResponse"))
		if !result.busy || attempt == 1 {
			break
		}
		select {
		case <-ctx.Done():
			return teamCheck{}
		case <-time.After(time.Second):
		}
	}
	return result
}

func (p *TeamSelection) checkTeams(ctx context.Context, token string) {
	ctx, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	p.credential = sha256.Sum256([]byte(token))
	var group sync.WaitGroup
	var count int
	for i := range p.Teams {
		if p.Teams[i].Limited {
			continue
		}
		if ctx.Err() != nil || count >= 16 {
			break
		}
		group.Add(1)
		go func(t *LoginTeam) { defer group.Done(); t.check = checkTeam(ctx, token, t.ID) }(&p.Teams[i])
		count++
		if count%4 == 0 {
			group.Wait()
		}
	}
	group.Wait()
}
func defaultTeam(teams []LoginTeam, saved int) int {
	priority := func(t LoginTeam) int {
		if t.Limited {
			return 1
		}
		if t.Refused() {
			return 2
		}
		return 0
	}
	best := saved
	for i, t := range teams {
		if priority(t) < priority(teams[best]) {
			best = i
		}
	}
	return best
}

func (r teamCheck) pickModel(team LoginTeam, preferred string, active bool) (string, string, error) {
	if r.busy {
		message := "AI Gateway did not answer for " + team.Slug
		if r.status != 0 {
			message += fmt.Sprintf(" (HTTP %d)", r.status)
		}
		if active && preferred != "" {
			return preferred, message + ". Keeping the current model.", nil
		}
		return "", "", errors.New(message + "; try again to switch providers")
	}
	if r.err != nil {
		return "", "", r.err
	}
	if len(r.models) == 0 {
		return "", "", errors.New("the selected team has no Gateway models")
	}
	if slices.Contains(r.models, preferred) {
		return preferred, "", nil
	}
	return r.models[0], "", nil
}
