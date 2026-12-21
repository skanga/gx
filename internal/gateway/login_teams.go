package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

type LoginTeam struct {
	ID      string
	Slug    string
	Name    string
	Limited bool
	Current bool `json:"-"`
	SAML    struct{ Enforced bool }
	check   teamCheck
}

var teamIdentifier = regexp.MustCompile("^[A-Za-z0-9_-]{1,128}$")

func loginTeams(ctx context.Context, issuer, token string) ([]LoginTeam, error) {
	base := issuer + "/v2/teams"
	if issuer == vercelIssuer {
		base = "https://api.vercel.com/v2/teams"
	}
	var teams []LoginTeam
	var cursor int64
	for page := 0; page < 10; page++ {
		endpoint := base
		if page > 0 {
			endpoint += "?until=" + strconv.FormatInt(cursor, 10)
		}
		req, err := http.NewRequestWithContext(ctx, "GET", endpoint, nil)
		if err != nil {
			return nil, err
		}
		req.Header.Set("Authorization", "Bearer "+token)
		req.Header.Set("Accept", "application/json")
		res, err := gatewayHTTPClient().Do(req)
		if err != nil {
			return nil, err
		}
		data, err := io.ReadAll(io.LimitReader(res.Body, (4<<20)+1))
		res.Body.Close()
		if err != nil || res.StatusCode != 200 || len(data) > 4<<20 {
			return nil, errors.New("could not load Vercel teams")
		}
		var result struct {
			Teams      []json.RawMessage
			Pagination struct{ Next *int64 }
		}
		if json.Unmarshal(data, &result) != nil || result.Teams == nil {
			return nil, errors.New("invalid Vercel team list")
		}
		for _, row := range result.Teams {
			var t LoginTeam
			if json.Unmarshal(row, &t) != nil || !teamIdentifier.MatchString(t.ID) || !teamIdentifier.MatchString(t.Slug) {
				continue
			}
			if strings.TrimSpace(t.Name) == "" || strings.IndexFunc(t.Name, func(r rune) bool { return !unicode.IsPrint(r) }) >= 0 {
				t.Name = t.Slug
			}
			teams = append(teams, t)
		}
		next := result.Pagination.Next
		if next == nil || *next <= 0 || page > 0 && *next >= cursor {
			break
		}
		cursor = *next
	}
	return teams, nil
}

func (s *deviceSession) selectTeam(ctx context.Context, choose func(context.Context, []LoginTeam, int) (int, error)) error {
	teams, err := loginTeams(ctx, s.Issuer, s.Access)
	if err != nil {
		return err
	}
	if len(teams) == 0 {
		return nil
	}
	index := 0
	if len(teams) > 1 {
		path, err := loginPath()
		if err != nil {
			return err
		}
		if last, err := readLogin(path); err == nil && last.Issuer == s.Issuer {
			for i, t := range teams {
				if t.ID == last.TeamID || t.Slug == last.TeamSlug {
					index = i
					teams[i].Current = true
					break
				}
			}
		}
		index, err = choose(ctx, teams, index)
		if err != nil {
			return err
		}
		if index < 0 || index >= len(teams) {
			return errors.New("invalid Vercel team selection")
		}
	}
	s.TeamID, s.TeamSlug = teams[index].ID, teams[index].Slug
	return nil
}
