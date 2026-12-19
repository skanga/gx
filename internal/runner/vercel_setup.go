package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode"

	"gx/internal/jsonwire"
	"gx/internal/mcp"
	"gx/internal/profile"
	"gx/internal/safepath"
)

// Setup belongs to one agent turn. A decline suppresses repeated copy questions.
type Setup struct {
	Child   bool
	Confirm mcp.Confirmation
	once    sync.Once
	gate    chan struct{}
	mark    error
}

var errHeadless = errors.New("gx did not run this command: this repository needs remote consent, and gx cannot ask here. Run the first remote command in the gx TUI or `gx ask` in a terminal.")
var errChild = errors.New("gx did not run this command: this repository is not set up for remote commands. Set it up from the main conversation first.")
var errDeclined = errors.New("gx did not run this command: the person declined copying this repository to Vercel. Do not retry in this turn.")
var errAbsent = errors.New("Vercel resource not found")

func setupFailure(step, reason string) error {
	return fmt.Errorf("gx did not run this command: remote setup failed: %s: %s", step, reason)
}

func boundedName(s string, limit int) bool {
	return len(s) > 0 && len(s) <= limit && strings.IndexFunc(s, unicode.IsControl) < 0
}

func (l vercelLogin) cliTeam() string {
	if l.dir == "" {
		return ""
	}
	path, err := filepath.EvalSymlinks(filepath.Join(l.dir, "config.json"))
	if err != nil {
		return ""
	}
	f, err := safepath.Open(path, false)
	if err != nil {
		return ""
	}
	defer f.Close()
	const limit = 64 << 10
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) > limit || !jsonwire.Valid(data) || !jsonwire.ValidWithinDepth(string(data), 10000) {
		return ""
	}
	var doc map[string]json.RawMessage
	var team string
	if json.Unmarshal(data, &doc) != nil || json.Unmarshal(doc["currentTeam"], &team) != nil || !boundedName(team, 256) {
		return ""
	}
	return team
}

type teamInfo struct{ ID, Slug, Name string }

func (t teamInfo) valid() bool {
	return boundedName(t.ID, 128) && boundedName(t.Slug, 256) && boundedName(t.Name, 256)
}

func (s *Setup) discover(ctx context.Context, storage, root string, login vercelLogin, cfg Config) (*Destination, error) {
	if s == nil {
		s = &Setup{}
	}
	s.once.Do(func() { s.gate = make(chan struct{}, 1) })
	select {
	case s.gate <- struct{}{}:
		defer func() { <-s.gate }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	saved := cfg.Remote
	if cfg.current != nil {
		saved = cfg.current.Load()
	}
	if saved == nil {
		if s.Child {
			return nil, errChild
		}
		if s.Confirm == nil {
			return nil, errHeadless
		}
	}
	if s.mark != nil {
		return nil, s.mark
	}
	var identity struct {
		User struct{ ID, DefaultTeamID string }
	}
	if err := login.get(ctx, "user", "/v2/user", &identity); err != nil {
		if errors.Is(err, errAbsent) {
			return nil, setupFailure("user", "unexpected reply")
		}
		return nil, err
	}
	user := identity.User
	if !boundedName(user.ID, 128) || user.DefaultTeamID != "" && !boundedName(user.DefaultTeamID, 128) {
		return nil, setupFailure("user", "unexpected reply")
	}
	setting, project, err := profile.SandboxDestination(storage, root)
	if err != nil {
		return nil, err
	}
	ref := setting
	if ref == "" {
		ref = login.cliTeam()
	}
	if ref == "" {
		ref = user.DefaultTeamID
	}
	explicit := project != ""
	if !explicit {
		project = "fx-sandbox"
	}
	if saved != nil && user.ID == saved.UserID && (ref == saved.TeamSlug || ref == saved.TeamID) && project == saved.ProjectName {
		if hasConsent(storage, root, *saved) {
			return saved, nil
		}
		ref = saved.TeamID
	}
	if s.Child {
		return nil, errChild
	}
	if s.Confirm == nil {
		return nil, errHeadless
	}
	var team teamInfo
	err = errAbsent
	if ref != "" {
		if ref == "." || ref == ".." {
			return nil, setupFailure("team", "unexpected reply")
		}
		err = login.get(ctx, "team", "/v2/teams/"+url.PathEscape(ref), &team)
	}
	if errors.Is(err, errAbsent) {
		var page struct{ Teams []teamInfo }
		err = login.get(ctx, "teams", "/v2/teams?limit=10", &page)
		if err != nil && !errors.Is(err, errAbsent) {
			return nil, err
		}
		if err == nil && page.Teams == nil {
			return nil, setupFailure("teams", "unexpected reply")
		}
		var names []string
		for _, item := range page.Teams {
			if !item.valid() {
				return nil, setupFailure("teams", "unexpected reply")
			}
			if len(names) < 10 {
				names = append(names, item.Slug)
			}
		}
		reason := "no Vercel team is selected."
		if setting != "" {
			reason = fmt.Sprintf("Vercel team %q (from sandbox_team) was not found.", setting)
		}
		if len(names) > 0 {
			reason += " Available teams: " + strings.Join(names, ", ") + "."
		}
		return nil, fmt.Errorf("gx did not run this command: %s Ask the person which team to use and run `gx config set sandbox_team <slug>`.", reason)
	}
	if err != nil {
		return nil, err
	}
	if !team.valid() || team.ID == "." || team.ID == ".." {
		return nil, setupFailure("team", "unexpected reply")
	}
	var found struct{ ID, Name string }
	err = login.get(ctx, "project", "/v9/projects/"+url.PathEscape(project)+"?teamId="+url.QueryEscape(team.ID), &found)
	if errors.Is(err, errAbsent) {
		if explicit {
			return nil, fmt.Errorf("gx did not run this command: Vercel project %q (from sandbox_project) was not found on team %q. Ask the person for a project name and run `gx config set sandbox_project <name>`.", project, team.Slug)
		}
	} else if err != nil {
		return nil, err
	} else {
		if !boundedName(found.ID, 128) || !boundedName(found.Name, 256) {
			return nil, setupFailure("project", "unexpected reply")
		}
		project = found.Name
	}
	if err := s.askCopy(ctx, team.Name, project); err != nil {
		return nil, err
	}
	if found.ID == "" {
		createPath := "/v11/projects?teamId=" + url.QueryEscape(team.ID)
		err = login.request(ctx, "create project", "POST", createPath, strings.NewReader(`{"name":"fx-sandbox"}`), &found)
		if errors.Is(err, errConflict) {
			err = login.get(ctx, "project", "/v9/projects/fx-sandbox?teamId="+url.QueryEscape(team.ID), &found)
		}
		if err != nil {
			return nil, err
		}
		if !boundedName(found.ID, 128) || found.Name != "fx-sandbox" {
			return nil, setupFailure("create project", "unexpected reply")
		}
	}
	chosen := Destination{Backend: "vercel", TeamID: team.ID, TeamSlug: team.Slug, ProjectID: found.ID, ProjectName: found.Name, UserID: user.ID, ConfirmedAt: time.Now().UTC().Format(time.RFC3339)}
	if err := cfg.saveConsent(ctx, storage, root, saved, chosen); err != nil {
		return nil, err
	}
	return &chosen, nil
}

func (s *Setup) askCopy(ctx context.Context, team, project string) error {
	form := mcp.Form{
		Message:         fmt.Sprintf("Copy this repository to Vercel team %s, project %s? gx copies its tracked and unignored files to a sandbox there for remote commands.", team, project),
		RequestedSchema: json.RawMessage(`{"type":"object","required":["copy"],"properties":{"copy":{"type":"string","enum":["Yes","No"]}}}`),
		Fields: []mcp.FormField{{
			Name: "copy", Kind: "string", Required: true,
			Options: []mcp.FormOption{{Value: "Yes", Label: "Yes"}, {Value: "No", Label: "No"}},
		}},
	}
	wait, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	answer, err := s.Confirm(wait, "Vercel sandbox", form)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if wait.Err() != nil {
		s.mark = errors.New("gx did not run this command: the remote copy question was not answered in 15 minutes. Do not retry in this turn.")
		return s.mark
	}
	if err != nil {
		return setupFailure("copy", "the question could not be shown or answered")
	}
	switch {
	case answer.Action == "accept" && string(answer.Content["copy"]) == `"Yes"`:
		return nil
	case answer.Action == "cancel" || answer.Action == "decline" || answer.Action == "accept" && string(answer.Content["copy"]) == `"No"`:
		s.mark = errDeclined
		return s.mark
	default:
		return setupFailure("copy", "the answer did not fit the question")
	}
}
