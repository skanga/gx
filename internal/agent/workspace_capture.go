package agent

import (
	"context"
	"encoding/json"
	"gx/internal/workspace"
	"path/filepath"
	"slices"

	"gx/internal/capture"
	"gx/internal/profile"
)

type turnCapture struct {
	ctx                   context.Context
	dir, profile, session string
	start                 chan error
	mainRoot              string
	reached               []string
}

func (a *Agent) beginCapture(ctx context.Context, resume bool) *turnCapture {
	if a.Profile == "" {
		return nil
	}
	settings, err := profile.SettingsJSON(a.Profile)
	var flags struct {
		Experimental struct {
			Capture bool `json:"workspace_capture"`
		} `json:"experimental"`
	}
	if err != nil || json.Unmarshal(settings, &flags) != nil || !flags.Experimental.Capture {
		return nil
	}
	c := &turnCapture{ctx: ctx, dir: a.Workspace.Root, profile: a.Profile, session: a.Session.ID()}
	if resume {
		if records := a.Session.StartCaptures(); len(records) > 0 {
			for i, raw := range records {
				var r struct {
					Root  string `json:"work_tree"`
					Phase string `json:"phase"`
				}
				if json.Unmarshal(raw, &r) == nil && r.Phase == "start" {
					if i == 0 {
						c.mainRoot = r.Root
					} else if r.Root != "" {
						c.reached = append(c.reached, r.Root)
					}
				}
			}
			return c
		}
	}
	c.start = make(chan error, 1)
	go func() {
		record := capture.Record(ctx, c.dir, c.profile, c.session, "start", "")
		var info struct {
			Root string `json:"work_tree"`
		}
		_ = json.Unmarshal(record, &info)
		c.mainRoot = info.Root
		c.start <- a.Session.RecordWorkspaceCapture(record)
	}()
	return c
}

func (c *turnCapture) wait() error {
	if c == nil || c.start == nil {
		return nil
	}
	err := <-c.start
	c.start = nil
	return err
}

func (c *turnCapture) end() []json.RawMessage {
	if c == nil {
		return nil
	}
	records := []json.RawMessage{capture.Record(c.ctx, c.dir, c.profile, c.session, "end", "")}
	for _, dir := range c.reached {
		records = append(records, capture.Record(c.ctx, dir, c.profile, c.session, "end", ""))
	}
	return records
}

func (c *turnCapture) reach(a *Agent, action *workspace.Action) error {
	if c == nil || len(c.reached) >= 8 {
		return nil
	}
	dir := action.Target
	switch {
	case action.Edit != nil:
		dir = filepath.Dir(dir)
	case action.Call.Name != "shell":
		return nil
	}
	root := capture.WorkTree(c.ctx, dir, c.profile)
	if root == "" || root == c.mainRoot || slices.Contains(c.reached, root) {
		return nil
	}
	c.reached = append(c.reached, root)
	return a.Session.RecordWorkspaceCapture(capture.Record(c.ctx, root, c.profile, c.session, "start", action.Call.Name))
}
