package session

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gx/internal/jsonwire"
	"gx/internal/profile"
)

type fxChild struct {
	id, work, name string
	seq            uint64
	open, closed   bool
	outcome        string
	spawn, finish  json.RawMessage
}

// A child keeps its original position in listings when it starts new work.
// Address lookup uses the newest matching spawn or finish, including a close.
type fxFamily struct {
	children []fxChild
	byID     map[string]int
	lastSeq  uint64
	forkSeq  uint64
	parent   string
	pending  map[fxWorkKey]fxPendingReport
}

type fxWorkKey struct {
	Child string `json:"child"`
	Work  string `json:"work_id"`
}

// Completed work can still owe a report after another work has started.
// fx records delivery separately from the child's finish.
func (f *fxFamily) observeForImport(dir string, r fxRecord) error {
	f.lastSeq = r.Seq
	if err := f.observe(r); err != nil || r.Seq <= f.forkSeq {
		return err
	}
	switch r.Kind {
	case "child_spawned":
		var spawn struct{ Replaces string }
		if json.Unmarshal(r.Data, &spawn) == nil {
			delete(f.pending, fxWorkKey{r.Child, spawn.Replaces})
		}
	case "child_finished":
		var finish fxReportFinish
		if len(r.Data) > 0 && json.Unmarshal(r.Data, &finish) != nil {
			return ErrInvalidSessionFormat
		}
		var owed bool
		if finish.Report != nil {
			owed = *finish.Report
		} else if i, ok := f.byID[r.Child]; len(r.Data) == 0 && ok && f.children[i].work == r.WorkID && (r.Outcome == "interrupted" || r.Outcome == "lost") {
			var spawn struct{ Report *string }
			owed = json.Unmarshal(f.children[i].spawn, &spawn) == nil && spawn.Report != nil
		}
		if owed {
			if f.pending == nil {
				f.pending = make(map[fxWorkKey]fxPendingReport)
			}
			key := fxWorkKey{r.Child, r.WorkID}
			if _, exists := f.pending[key]; !exists {
				if len(r.Data) == 0 {
					if i, ok := f.byID[r.Child]; ok {
						var spawn struct{ By string }
						if json.Unmarshal(f.children[i].spawn, &spawn) == nil {
							finish.By = spawn.By
						}
					}
				}
				f.pending[key] = fxPendingReport{key: key, seq: r.Seq, outcome: r.Outcome, finish: finish}
			}
		}
	case "item":
		if r.Type == "child_report" {
			raw, err := fxPiece(dir, r.Data)
			if err != nil {
				return err
			}
			var key fxWorkKey
			if jsonwire.Valid(raw) && decodeFXFields(raw, map[string]any{"child": &key.Child, "work_id": &key.Work}) {
				delete(f.pending, key)
			}
		}
	}
	return nil
}

func (f *fxFamily) observe(r fxRecord) error {
	switch r.Kind {
	case "session_created":
		f.parent = r.Parent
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
				c.outcome, c.finish = r.Outcome, r.Data
			}
			return nil
		}
		var name string
		if !jsonwire.Valid(r.Data) || !decodeFXFields(r.Data, map[string]any{"agent": &name}) || !agentNamePattern.MatchString(name) {
			name = ""
		}
		c := fxChild{id: r.Child, work: r.WorkID, name: name, open: true, seq: r.Seq, spawn: r.Data}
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

// addressed preserves fx's newest binding, even for a closed child. Give
// shadowed live children stable handles without changing journal replay.
func (f fxFamily) addressed() fxFamily {
	newest := make(map[string]fxChild)
	for _, c := range f.children {
		if c.seq > newest[c.name].seq {
			newest[c.name] = c
		}
	}
	if len(newest) == len(f.children) {
		return f
	}
	f.children = slices.Clone(f.children)
	next := make(map[string]int)
	for i, c := range f.children {
		if c.closed || c.name == "" || newest[c.name].id == c.id {
			continue
		}
		for n := max(2, next[c.name]); ; n++ {
			suffix := fmt.Sprintf("-%d", n)
			alias := c.name[:min(len(c.name), 64-len(suffix))] + suffix
			if _, taken := newest[alias]; taken {
				continue
			}
			next[c.name] = n + 1
			newest[alias] = c
			f.children[i].name = alias
			break
		}
	}
	return f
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
	v2 := filepath.Join(base, "v2")
	if err := checkStoreDirectory(v2); err != nil {
		return Detail{}, err
	}
	// Named children become visible only after family conversion.
	base = v2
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

func (c fxChild) savedWork(instructions string) (ChildWork, error) {
	var saved struct {
		Purpose json.RawMessage
		Report  string
	}
	if err := json.Unmarshal(c.spawn, &saved); err != nil {
		return ChildWork{}, err
	}
	purpose, err := fxSnapshotBytes(saved.Purpose)
	if err != nil {
		return ChildWork{}, err
	}
	work := ChildWork{Instructions: instructions, Outcome: c.outcome}
	if p := string(purpose); p != "" && childPurpose(p) == p {
		work.Purpose = p
	}
	if work.Purpose == "" {
		work.Purpose = childPurpose(instructions)
	}
	if work.Outcome == "ok" {
		work.Outcome = "completed"
	}
	switch saved.Report {
	case "never", "every_turn", "final":
		work.Report = saved.Report
	default:
		work.Report = "final"
	}
	return work, nil
}

// Use the roster at each journal boundary when sealing a turn. Forking an
// earlier turn must include only the children that existed at that point.
func (f fxFamily) setRoster(state *snapshot) {
	state.Children = nil
	state.ChildOrder = nil
	state.ChildTasks = nil
	for _, c := range f.children {
		if c.name == "" || c.closed {
			continue
		}
		if state.Children == nil {
			state.Children = make(map[string]string)
		}
		if _, exists := state.Children[c.name]; !exists {
			state.ChildOrder = append(state.ChildOrder, c.name)
		}
		state.Children[c.name] = c.id
		if c.open {
			state.ChildTasks = append(state.ChildTasks, ChildTask{Agent: c.name, ChildID: c.id, WorkID: c.work})
		}
	}
}

func fxChildHasLog(source, id string) (bool, error) {
	dir := filepath.Join(source, id)
	if err := checkStoreDirectory(dir); err != nil {
		return false, err
	}
	info, err := os.Lstat(filepath.Join(dir, "log.jsonl"))
	if os.IsNotExist(err) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !info.Mode().IsRegular() {
		return false, ErrUnsafeRecoveryPath
	}
	return true, nil
}

// A lost child still owns its name and ID. Save its work metadata so an
// explicit follow-up can reach it even after the fx source is removed.
func openLostFXChild(root, repo string, child fxChild) (*Session, error) {
	work, err := child.savedWork("")
	if err != nil {
		return nil, err
	}
	dir, err := sessionDir(root, repo)
	if err != nil {
		return nil, err
	}
	if err := ensureDir(dir); err != nil {
		return nil, err
	}
	s, err := lockSession(dir, repo, child.id)
	if err != nil {
		return nil, err
	}
	state := s.state
	state.ChildWork = &work
	state.AgentProfile, err = profile.ImportFXAgent(child.spawn)
	if err != nil {
		s.Close()
		return nil, err
	}
	state.FXMissingChildLog = true
	if err := s.saveMetadata(state); err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (f fxFamily) restoreChildren(parent *Session, state *snapshot, source string) error {
	// Materialize descendants while the source and destination parent leases
	// are held. Only publishing the parent's snapshot makes the copies visible.

	// fx repairs unfinished work in child creation order after replay.
	for _, c := range f.children {
		if !c.open {
			continue
		}
		hasLog, err := fxChildHasLog(source, c.id)
		if err != nil {
			return err
		}
		outcome := "lost"
		if hasLog {
			outcome = "interrupted"
		}
		if err := f.observeForImport(source, fxRecord{Seq: f.lastSeq + 1, Kind: "child_finished", Child: c.id, WorkID: c.work, Outcome: outcome}); err != nil {
			return err
		}
	}
	f = f.addressed()
	f.setRoster(state)
	newest := make(map[string]fxChild)
	for _, c := range f.children {
		if c.seq > newest[c.name].seq {
			newest[c.name] = c
		}
	}
	for _, c := range f.children {
		var finish struct {
			Cause string
		}
		if len(c.finish) > 0 && json.Unmarshal(c.finish, &finish) != nil {
			return ErrInvalidSessionFormat
		}
		if c.name == "" {
			continue
		}
		if !validID(c.id) || parent.childDepth >= maxChildDepth {
			return ErrInvalidSessionFormat
		}
		dest, err := childProfile(parent.canonicalProfile, parent.id, true)
		if err != nil {
			return err
		}
		hasLog, err := fxChildHasLog(source, c.id)
		if err != nil {
			return err
		}
		var s *Session
		if !hasLog && c.outcome == "lost" {
			s, err = openLostFXChild(dest, state.workspace(), c)
		} else {
			s, err = openFXFamilyMember(dest, state.workspace(), c.id, filepath.Join(source, c.id), true, parent, &c)
		}
		if err != nil {
			return fmt.Errorf("restore fx subagent %s: %w", c.name, err)
		}
		if err := s.Close(); err != nil {
			return err
		}
		if c.closed && newest[c.name].id == c.id {
			if state.ClosedChildren == nil {
				state.ClosedChildren = map[string]string{}
			}
			state.ClosedChildren[c.name] = c.id
			if finish.Cause == "user_close" {
				state.UserClosedChildren = append(state.UserClosedChildren, c.name)
			}
		}
	}
	return f.restoreReports(state, source, parent.id)
}
