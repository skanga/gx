package gateway

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"path/filepath"

	"gx/internal/filelock"
	"gx/internal/profile"
)

var ErrNoVercelLogin = errors.New("run gx login vercel first")

var ErrTeamListUnavailable = errors.New("Could not reach Vercel to list teams. The current team is unchanged.")
var ErrNoVercelTeams = errors.New("No Vercel teams are available for this account.")

type TeamSwitch struct {
	LoginTeam
	Model, Warning string
	loginID        string
}

// TeamSelection pins the login and team shown to the user. A concurrent
// refresh may rotate the token, but a different login or team requires a new choice.
type TeamSelection struct {
	Teams                 []LoginTeam
	Current               int
	loginID, originalTeam string
	credential            [sha256.Size]byte
}

func LoadTeams(ctx context.Context) (*TeamSelection, error) {
	s, ok, err := savedLoginCredential(ctx, true)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, ErrNoVercelLogin
	}
	rows, err := loginTeams(ctx, s.Issuer, s.Access)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, ErrTeamListUnavailable
	}
	if len(rows) == 0 {
		return nil, ErrNoVercelTeams
	}
	p := &TeamSelection{Teams: rows, loginID: s.ID, originalTeam: s.TeamID}
	for i, t := range rows {
		if t.ID == s.TeamID || t.Slug == s.TeamSlug {
			p.Current = i
			rows[i].Current = true
			break
		}
	}
	p.checkTeams(ctx, s.Access)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	p.Current = defaultTeam(rows, p.Current)
	return p, nil
}
func (p *TeamSelection) Apply(ctx context.Context, id, preferredModel string, active bool, notify func(string, string)) (result TeamSwitch, resultErr error) {
	var selected LoginTeam
	for _, team := range p.Teams {
		if team.ID == id {
			selected = team
			break
		}
	}
	if selected.ID == "" {
		return TeamSwitch{}, errors.New("no Vercel team selected")
	}
	if selected.Limited && notify == nil {
		return TeamSwitch{}, errors.New("the selected team requires its own Vercel sign-in; choose it with /login gateway inside gx")
	}
	s, ok, err := savedLoginCredential(ctx, true)
	if err != nil {
		return TeamSwitch{}, err
	}
	changed := errors.New("Vercel login or team changed; choose the team again")
	if !ok || s.ID != p.loginID || s.TeamID != p.originalTeam {
		return TeamSwitch{}, changed
	}
	candidate := s
	stepUp := selected.Limited
	committed := false
	check := selected.check
	if stepUp {
		candidate, err = deviceGrant(ctx, s.Issuer, s.Client, id, notify)
		if err != nil {
			return TeamSwitch{}, err
		}
		// Registered before the file lock's defer so cleanup sees the committed login.
		defer func() {
			if resultErr != nil && !committed {
				resultErr = errors.Join(resultErr, discardGrant(ctx, candidate))
			}
		}()
		rows, err := loginTeams(ctx, candidate.Issuer, candidate.Access)
		if err != nil {
			return TeamSwitch{}, err
		}
		found := false
		for _, row := range rows {
			if row.ID == id && !row.Limited {
				selected = row
				found = true
				break
			}
		}
		if !found {
			return TeamSwitch{}, errors.New("new Vercel login does not grant access to the selected team")
		}
		check = teamCheck{}
	}
	if check.models == nil && check.err == nil || sha256.Sum256([]byte(candidate.Access)) != p.credential {
		check = checkTeam(ctx, candidate.Access, id)
	}
	if err := ctx.Err(); err != nil {
		return TeamSwitch{}, err
	}
	model, warning, err := check.pickModel(selected, preferredModel, active)
	if err != nil {
		return TeamSwitch{}, err
	}
	path, err := loginPath()
	if err != nil {
		return TeamSwitch{}, err
	}
	lock, err := filelock.ForPath(ctx, path)
	if err != nil {
		return TeamSwitch{}, err
	}
	defer lock.Close()
	latest, err := readLogin(path)
	if err != nil || latest.ID != s.ID || latest.TeamID != s.TeamID || latest.Access != s.Access {
		return TeamSwitch{}, changed
	}
	if err := ctx.Err(); err != nil {
		return TeamSwitch{}, err
	}
	if stepUp {
		if err := candidate.newID(); err != nil {
			return TeamSwitch{}, err
		}
		latest = candidate
	}
	latest.TeamID, latest.TeamSlug, latest.Preferred = id, selected.Slug, false
	if err := writeLogin(path, latest); err != nil {
		return TeamSwitch{}, err
	}
	committed = true
	if _, err := profile.SetGatewayCredentialSource(filepath.Dir(path), "fx_login"); err != nil {
		return TeamSwitch{}, fmt.Errorf("changed the Vercel team but could not save the Gateway credential preference: %w", err)
	}
	selected.check = check
	return TeamSwitch{LoginTeam: selected, Model: model, Warning: warning, loginID: latest.ID}, nil
}

// PrepareActivation reuses the model list already checked by the terminal team picker.
func (s TeamSwitch) PrepareActivation(ctx context.Context) (VercelActivation, error) {
	auth, err := catalogCredentialForSource(ctx, "fx_login")
	if err != nil {
		return VercelActivation{}, err
	}
	if auth.loginID != s.loginID || auth.Team != s.ID {
		return VercelActivation{}, errors.New("Vercel login or team changed during activation")
	}
	origin, err := Origin()
	if err != nil {
		return VercelActivation{}, err
	}
	check, cancel := context.WithTimeout(ctx, teamCreditsWait)
	defer cancel()
	credits, _ := fetchCredits(check, origin, auth.Key, auth.Team)
	if err := ctx.Err(); err != nil {
		return VercelActivation{}, err
	}
	return vercelActivation(s.Model, origin, auth, credits, s.check.passMarks), nil
}
