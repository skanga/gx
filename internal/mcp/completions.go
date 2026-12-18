package mcp

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync/atomic"

	"gx/internal/profile"
)

// CompletionStatuses lets the composer read live status while a tool call is
// running. Only the foreground runtime publishes connection and catalog changes.
type CompletionStatuses struct {
	current atomic.Pointer[completionSnapshot]
}

type completionSnapshot struct {
	storage, cwd string
	rows         map[string]liveCompletion
	attention    string
}

type liveCompletion struct {
	key         inventoryKey
	description string
	diagnostic  ServerDiagnostic
	dead        *atomic.Bool
}

// ServerDiagnostic contains only fields suitable for a user-requested trace.
type ServerDiagnostic struct {
	Name       string `json:"name"`
	State      string `json:"state"`
	Transport  string `json:"transport"`
	Tools      int    `json:"tools"`
	SignedIn   bool   `json:"signed_in"`
	NeedsLogin bool   `json:"needs_login"`
	Error      string `json:"error,omitempty"`
	Issue      string `json:"-"`
	Reason     string `json:"-"`
}

func diagnostic(s Server) ServerDiagnostic {
	d := ServerDiagnostic{Name: s.Name, State: s.Status, Transport: s.Transport}
	switch s.Status {
	case "not_started":
		d.State = "idle"
	case "missing_env", "invalid_env":
		d.Issue = s.Status
	}
	return d
}

func (d ServerDiagnostic) attention() string {
	switch {
	case d.Reason == "login_refused":
		return "refused the saved login"
	case d.NeedsLogin:
		return "needs login"
	case d.State == "waiting_for_approval":
		return "is waiting for approval"
	case d.State == "missing_env":
		return "needs a variable"
	case d.State == "invalid_env":
		return "can't use a variable"
	case d.State == "retrying":
		return "is retrying"
	case d.State == "failed":
		return "failed"
	}
	return ""
}

func (v *CompletionStatuses) Attention() string {
	if snapshot := v.current.Load(); snapshot != nil {
		return snapshot.attention
	}
	return ""
}

type ServerCompletion struct {
	Name, Source, Description, Mod, Transport string
	key                                       inventoryKey
}

// Inline commands insert the name without quoting. Other configured
// names remain available in the server browser.
func (row ServerCompletion) CanComplete() bool {
	return validName.MatchString(row.Name) && !strings.HasPrefix(row.Name, "-")
}

func (row ServerCompletion) matches(s Server) bool {
	return row.Name == s.Name && row.key == (inventoryKey{s.identity, s.Source, s.File, s.Status})
}

func (row ServerCompletion) SameDefinition(other ServerCompletion) bool {
	return row.Name == other.Name && row.key == other.key
}

func (r *Runtime) publishCompletions(connecting string) {
	if r.Completions == nil {
		return
	}
	next := &completionSnapshot{storage: r.storage, cwd: r.cwd, rows: make(map[string]liveCompletion)}
	var count int
	for _, s := range r.servers {
		row := liveCompletion{key: inventoryKey{s.identity, s.Source, s.File, s.Status}}
		d := diagnostic(s)
		failure := r.failures[s.Name]
		if c := r.connections[s.Name]; failure == nil && c != nil && (needsHTTPLogin(c.initialListError) || storeUnreadable(c.initialListError)) {
			failure = c.initialListError
		}
		if failure == nil && r.connections[s.Name] == nil {
			failure = r.challenges[s.Name].err
		}
		switch {
		case s.Name == connecting || r.starting[s.Name] != nil:
			d.State = "connecting"
			row.description = "connecting"
		case r.startupRetries[s.Name].attempts != 0:
			d.State = r.startupRetries[s.Name].status()
			d.Issue, d.Error = d.State, safeText(r.startupRetries[s.Name].failure.Error())
			row.description = d.State
		case s.Transport == "http" && needsHTTPLogin(failure):
			d.NeedsLogin, d.Issue = true, "needs_login"
			var refused loginRefusal
			switch {
			case errors.As(failure, &refused):
				d.Error = refused.Error() + "."
				d.Reason = "login_refused"
			case errors.Is(failure, errRefreshRefused):
				d.Reason = "refresh_refused"
			}
			row.description = "needs login"
		case storeUnreadable(failure):
			d.State, d.Issue, d.Reason, d.Error = "failed", "failed", "store_unreadable", safeText(failure.Error())
			row.description = "failed"
		case failure != nil:
			d.State, d.Issue = "failed", "failed"
			row.description = "failed"
		case r.connections[s.Name] != nil:
			c := r.connections[s.Name]
			d.State, d.Tools = "ready", len(c.catalog.Tools)
			row.dead = &c.dead
			row.description = r.display(s).statusText()
		default:
			row.description = s.statusText()
		}
		row.diagnostic = d
		if words := d.attention(); words != "" {
			count++
			next.attention = d.Name + " " + words + " · /mcp"
		}
		next.rows[s.Name] = row
	}
	if count > 1 {
		next.attention = fmt.Sprintf("%d MCP need attention · /mcp", count)
	}
	r.Completions.current.Store(next)
}

func (v *CompletionStatuses) forWorkspace(storage, cwd string) *completionSnapshot {
	live := v.current.Load()
	if live == nil || live.storage != storage {
		return nil
	}
	if live.cwd != cwd {
		resolved, err := filepath.EvalSymlinks(cwd)
		if err != nil || live.cwd != resolved {
			return nil
		}
	}
	return live
}

// Servers reads current configuration so edits and approval changes take effect
// even before the next turn. A live status applies only to the same definition.
func (v *CompletionStatuses) Servers(storage, cwd string, allowed profile.NameList) []ServerCompletion {
	servers, _, err := Inventory(storage, cwd)
	if err != nil {
		return nil
	}
	live := v.forWorkspace(storage, cwd)
	result := make([]ServerCompletion, 0, len(servers))
	for _, s := range servers {
		if !allowed.Allows(s.Name) {
			continue
		}
		desc := s.statusText()
		if live != nil {
			row, ok := live.rows[s.Name]
			if ok && row.key == (inventoryKey{s.identity, s.Source, s.File, s.Status}) {
				desc = row.description
				if row.dead != nil && row.dead.Load() {
					desc = "failed"
				}
			}
		}
		result = append(result, ServerCompletion{Name: s.Name, Source: s.Source, Description: desc, Mod: s.Mod, Transport: s.Transport, key: inventoryKey{s.identity, s.Source, s.File, s.Status}})
	}
	return result
}

// Diagnostics reads current definitions and matches them to the immutable live
// snapshot. Collecting a report never contacts an MCP server.
func (v *CompletionStatuses) Diagnostics(storage, cwd string, allowed profile.NameList) ([]ServerDiagnostic, error) {
	servers, _, err := Inventory(storage, cwd)
	if err != nil {
		return nil, err
	}
	live := v.forWorkspace(storage, cwd)
	var result []ServerDiagnostic
	for _, s := range servers {
		if !allowed.Allows(s.Name) {
			continue
		}
		d := diagnostic(s)
		if live != nil {
			if row, ok := live.rows[s.Name]; ok && row.key == (inventoryKey{s.identity, s.Source, s.File, s.Status}) {
				d = row.diagnostic
				if row.dead != nil && row.dead.Load() {
					d.State, d.Issue = "failed", "failed"
				}
			}
		}
		if d.State == "ready" && s.Transport == "http" {
			grant, _, _ := readGrant(context.Background(), storage, cwd, s)
			d.SignedIn = grant.usableAccess() != ""
		}
		result = append(result, d)
	}
	return result, nil
}
