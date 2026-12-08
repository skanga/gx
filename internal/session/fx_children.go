package session

import (
	"fmt"
	"os"
	"path/filepath"

	"strings"

	"gx/internal/jsonwire"
)

type fxChild struct {
	id, work, name string
	seq            uint64
	open, closed   bool
}

// A child keeps its original position in listings when it starts new work.
// Address lookup uses the newest matching spawn or finish, including a close.
type fxFamily struct {
	children []fxChild
	byID     map[string]int
	forkSeq  uint64
}

func (f *fxFamily) observe(r fxRecord) error {
	switch r.Kind {
	case "session_created":
		if r.ForkedFrom != nil {
			f.forkSeq = r.ForkedFrom.Seq
		}
	case "child_spawned", "child_finished":
		if r.Seq <= f.forkSeq {
			return nil
		}
		if !sessionIDPattern.MatchString(r.Child) || !filepath.IsLocal(r.Child) || r.Child == "." || r.WorkID == "" {
			return ErrInvalidSessionFormat
		}
		i, exists := f.byID[r.Child]
		if r.Kind == "child_finished" {
			switch r.Outcome {
			case "ok", "failed", "interrupted", "lost", "cancelled":
			default:
				return ErrInvalidSessionFormat
			}
			if exists && f.children[i].open && f.children[i].work == r.WorkID {
				c := &f.children[i]
				var closed bool
				c.closed = jsonwire.Valid(r.Data) && decodeFXFields(r.Data, map[string]any{"closed": &closed}) && closed
				c.open, c.seq = false, r.Seq
			}
			return nil
		}
		var name string
		if !jsonwire.Valid(r.Data) || !decodeFXFields(r.Data, map[string]any{"agent": &name}) || !agentNamePattern.MatchString(name) {
			name = ""
		}
		c := fxChild{id: r.Child, work: r.WorkID, name: name, open: true, seq: r.Seq}
		if exists {
			f.children[i] = c
		} else {
			if f.byID == nil {
				f.byID = make(map[string]int)
			}
			f.byID[r.Child] = len(f.children)
			f.children = append(f.children, c)
		}
	}
	return nil
}

func (f *fxFamily) named(parent, name string) (string, error) {
	var best fxChild
	var names []string
	seen := make(map[string]bool)
	for _, c := range f.children {
		if c.name == name && c.seq > best.seq {
			best = c
		}
		if c.name != "" && !c.closed && !seen[c.name] {
			seen[c.name] = true
			names = append(names, c.name)
		}
	}
	if best.id != "" {
		return best.id, nil
	}
	note := "it has no agents"
	if len(names) > 0 {
		note = "its agents: " + strings.Join(names, ", ")
	}
	return "", &AgentAddressError{"AgentNotFound", fmt.Sprintf("session %s has no agent named %s; %s", parent, name, note)}
}

func inspectFXAddress(root string, parts []string, tail int) (Detail, error) {
	base, err := sessionCatalogDir(root)
	if err != nil {
		return Detail{}, err
	}
	base = filepath.Join(base, "v2")
	if err := checkStoreDirectory(base); err != nil {
		return Detail{}, err
	}
	id := parts[0]
	for i, name := range parts[1:] {
		dir := filepath.Join(base, id)
		if err := checkStoreDirectory(dir); err != nil {
			return Detail{}, err
		}
		var family fxFamily
		_, isRoot, err := readFXJournal(filepath.Join(dir, "log.jsonl"), id, family.observe)
		if err != nil {
			return Detail{}, err
		}
		if isRoot != (i == 0) {
			return Detail{}, os.ErrNotExist
		}
		id, err = family.named(strings.Join(parts[:i+1], "/"), name)
		if err != nil {
			return Detail{}, err
		}
	}
	dir := filepath.Join(base, id)
	if err := checkStoreDirectory(dir); err != nil {
		return Detail{}, err
	}
	detail, err := inspectFXJournalRole(dir, id, tail, false)
	detail.Address = strings.Join(parts, "/")
	return detail, err
}
