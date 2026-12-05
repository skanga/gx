package gateway

import (
	"context"
	"errors"
	"gx/internal/filelock"
)

var ErrNoVercelLogin = errors.New("run gx login vercel first")

type TeamSwitch struct {
	LoginTeam
	Model string
}

// TeamSelection pins the login and team shown to the user. A concurrent
// refresh may rotate the token, but a different login or team requires a new choice.
type TeamSelection struct {
	Teams                 []LoginTeam
	Current               int
	loginID, originalTeam string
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
		return nil, err
	}
	if len(rows) == 0 {
		return nil, errors.New("no Vercel teams available")
	}
	p := &TeamSelection{Teams: rows, loginID: s.ID, originalTeam: s.TeamID}
	for i, t := range rows {
		if t.ID == s.TeamID || t.Slug == s.TeamSlug {
			p.Current = i
			break
		}
	}
	return p, nil
}
func (p *TeamSelection) Apply(ctx context.Context, id, preferredModel string) (TeamSwitch, error) {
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
	if selected.Limited {
		return TeamSwitch{}, errors.New("the selected team requires its own Vercel sign-in")
	}
	s, ok, err := savedLoginCredential(ctx, true)
	if err != nil {
		return TeamSwitch{}, err
	}
	changed := errors.New("Vercel login or team changed; choose the team again")
	if !ok || s.ID != p.loginID || s.TeamID != p.originalTeam {
		return TeamSwitch{}, changed
	}
	catalog, err := catalogFor(ctx, RequestAuth{Key: s.Access, Team: id}, false)
	if err != nil {
		return TeamSwitch{}, err
	}
	if len(catalog.Entries) == 0 {
		return TeamSwitch{}, errors.New("the selected team has no Gateway models")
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
	latest.TeamID, latest.TeamSlug, latest.Preferred = id, selected.Slug, true
	if err := writeLogin(path, latest); err != nil {
		return TeamSwitch{}, err
	}
	model := catalog.Entries[0].ID
	for _, entry := range catalog.Entries {
		if entry.ID == preferredModel {
			model = entry.ID
			break
		}
	}
	return TeamSwitch{selected, model}, nil
}
