package mcp

import (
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
}

type liveCompletion struct {
	key         inventoryKey
	description string
	dead        *atomic.Bool
}

type ServerCompletion struct {
	Name, Source, Description, Mod string
	key                            inventoryKey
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
	for _, s := range r.servers {
		row := liveCompletion{key: inventoryKey{s.identity, s.Source, s.File, s.Status}}
		switch {
		case s.Name == connecting:
			row.description = "connecting"
		case s.Transport == "http" && needsHTTPLogin(r.failures[s.Name]):
			row.description = "needs login"
		case r.failures[s.Name] != nil:
			row.description = "failed"
		case r.connections[s.Name] != nil:
			c := r.connections[s.Name]
			row.dead = &c.dead
			row.description = r.display(s).statusText()
		default:
			continue
		}
		next.rows[s.Name] = row
	}
	r.Completions.current.Store(next)
}

// Servers reads current configuration so edits and approval changes take effect
// even before the next turn. A live status applies only to the same definition.
func (v *CompletionStatuses) Servers(storage, cwd string, allowed profile.NameList) []ServerCompletion {
	servers, _, err := Inventory(storage, cwd)
	if err != nil {
		return nil
	}
	live := v.current.Load()
	result := make([]ServerCompletion, 0, len(servers))
	for _, s := range servers {
		if !allowed.Allows(s.Name) {
			continue
		}
		desc := s.statusText()
		if live != nil && live.storage == storage && live.cwd == cwd {
			row, ok := live.rows[s.Name]
			if ok && row.key == (inventoryKey{s.identity, s.Source, s.File, s.Status}) {
				desc = row.description
				if row.dead != nil && row.dead.Load() {
					desc = "failed"
				}
			}
		}
		result = append(result, ServerCompletion{Name: s.Name, Source: s.Source, Description: desc, Mod: s.Mod, key: inventoryKey{s.identity, s.Source, s.File, s.Status}})
	}
	return result
}
