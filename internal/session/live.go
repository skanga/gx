package session

import (
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"time"

	"gx/internal/filelock"
	"gx/internal/model"
)

type LiveAgent struct {
	snapshotPath string
	LiveModel    string `json:"-"`
	updated      int64
	Name         string      `json:"name"`
	Address      string      `json:"address"`
	ID           string      `json:"id"`
	State        string      `json:"state"`
	Agents       []LiveAgent `json:"agents"`
}

type LiveSession struct {
	ID        string      `json:"id"`
	Title     string      `json:"title"`
	Workspace string      `json:"workspace_root"`
	Model     *string     `json:"saved_model"`
	State     string      `json:"state"`
	PID       int         `json:"pid"`
	Created   int64       `json:"created_at_ms"`
	Updated   int64       `json:"updated_at_ms"`
	Agents    []LiveAgent `json:"agents"`
}

type liveRecord struct {
	LiveSession
	Lease string
}

// TrackLive publishes a per-opening lease. A reader checking a closed or
// crashed owner never contends with another process resuming the session.
func (s *Session) TrackLive(model string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.memory {
		return nil
	}
	if s.lock == nil {
		return os.ErrClosed
	}
	if s.liveLease != nil {
		prev := s.live
		s.live.Model = &model
		s.live.Updated = time.Now().UnixMilli()
		if err := s.publishLive(); err != nil {
			s.live = prev
			return err
		}
		return nil
	}
	dir := filepath.Dir(s.path)
	tmp, err := os.CreateTemp(dir, s.id+".owner-*")
	if err != nil {
		return err
	}
	path := tmp.Name()
	if err = tmp.Close(); err != nil {
		return err
	}
	lease, err := filelock.Try(path)
	if err != nil {
		os.Remove(path)
		return err
	}
	// Only the session writer can publish a new lease. Reclaim leases
	// left by an earlier writer that crashed before Close.
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if entry.Type().IsRegular() && entry.Name() != filepath.Base(path) && strings.HasPrefix(entry.Name(), s.id+".owner-") {
			_ = os.Remove(filepath.Join(dir, entry.Name()))
		}
	}
	now := time.Now().UnixMilli()
	row := LiveSession{ID: s.id, Title: "Untitled session", Workspace: s.state.workspace(), State: "idle", PID: os.Getpid(), Created: now, Updated: now, Agents: []LiveAgent{}}
	if model != "" {
		row.Model = &model
	}
	if d := s.state.Summary; d != nil {
		row.Title = d.Title
		row.Created = d.Created
	}
	s.liveLease = lease
	s.live = liveRecord{row, filepath.Base(path)}
	if err = s.publishLive(); err != nil {
		lease.Close()
		os.Remove(path)
		s.liveLease = nil
		return err
	}
	return nil
}

func (s *Session) publishLive() error {
	f, err := os.CreateTemp(filepath.Dir(s.path), ".activity-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	err = json.NewEncoder(f).Encode(s.live)
	closeErr := f.Close()
	if err != nil {
		return err
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(f.Name(), s.path+".live")
}

func (s *Session) SetWorking(working bool) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.liveLease == nil {
		return nil
	}
	s.live.State = "working"
	if !working {
		s.live.State = "idle"
		if d := s.state.Summary; d != nil {
			s.live.Title = d.Title
		}
	}
	s.live.Updated = time.Now().UnixMilli()
	return s.publishLive()
}

func LiveSessions(root, repo string, all bool) ([]LiveSession, error) {
	rows := []LiveSession{}
	dir, repo, err := location(root, repo)
	if err != nil {
		return nil, err
	}
	dirs, err := catalogDirs(dir)
	if err != nil {
		return nil, err
	}
	for _, bucket := range dirs {
		entries, err := os.ReadDir(bucket)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			id, ok := strings.CutSuffix(entry.Name(), ".json.live")
			if !ok || !validID(id) || !entry.Type().IsRegular() {
				continue
			}
			record, err := readLiveSession(bucket, id)
			if err != nil {
				return nil, err
			}
			if record != nil && (all || record.Workspace == repo) {
				record.Agents = liveAgents(root, bucket, id, id, 1)
				rows = append(rows, *record)
			}
		}
	}
	sort.Slice(rows, func(i, j int) bool {
		if rows[i].Updated == rows[j].Updated {
			return rows[i].ID > rows[j].ID
		}
		return rows[i].Updated > rows[j].Updated
	})
	return rows, nil
}

func readLiveSession(bucket, id string) (*LiveSession, error) {
	f, err := openSnapshotFile(filepath.Join(bucket, id+".json.live"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var record liveRecord
	if json.NewDecoder(f).Decode(&record) != nil || record.ID != id || !strings.HasPrefix(record.Lease, id+".owner-") || filepath.Base(record.Lease) != record.Lease {
		return nil, nil
	}
	held, err := filelock.Held(filepath.Join(bucket, record.Lease))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !held {
		return nil, nil
	}
	return &record.LiveSession, nil
}

// Children and their creation order precede transcript data in a snapshot.
// An older session with no child metadata needs only its first field read.
func childLinks(bucket, id string) (map[string]string, []string) {
	f, err := openSnapshotFile(filepath.Join(bucket, id+".json"))
	if err != nil {
		return nil, nil
	}
	defer f.Close()
	d := json.NewDecoder(f)
	if tok, err := d.Token(); err != nil || tok != json.Delim('{') {
		return nil, nil
	}
	field, err := d.Token()
	if err != nil || field != "Children" {
		return nil, nil
	}
	var links map[string]string
	if d.Decode(&links) != nil {
		return nil, nil
	}
	var order []string
	if field, err = d.Token(); err == nil && field == "ChildOrder" {
		_ = d.Decode(&order)
	}
	return links, order
}

func orderedChildren(links map[string]string, order []string) []string {
	names := make([]string, 0, len(links))
	seen := make(map[string]bool, len(links))
	for _, name := range order {
		if _, ok := links[name]; ok && !seen[name] {
			names = append(names, name)
			seen[name] = true
		}
	}
	if len(names) < len(links) {
		for _, name := range slices.Sorted(maps.Keys(links)) {
			if !seen[name] {
				names = append(names, name)
			}
		}
	}
	return names
}

func liveAgents(root, bucket, id, address string, depth int) []LiveAgent {
	agents := []LiveAgent{}
	links, order := childLinks(bucket, id)
	if len(links) == 0 {
		return agents
	}
	childRoot, err := childProfile(root, id, false)
	var buckets []string
	if err == nil {
		buckets, _ = catalogDirs(filepath.Join(childRoot, "sessions", "_"))
	}
	for _, name := range orderedChildren(links, order) {
		child := links[name]
		if !validID(child) || !agentNamePattern.MatchString(name) {
			continue
		}
		entry := LiveAgent{Name: name, ID: child, Address: address + "/" + name, State: "idle", Agents: []LiveAgent{}}
		for _, dir := range buckets {
			info, err := os.Lstat(filepath.Join(dir, child+".json"))
			if err != nil || !info.Mode().IsRegular() {
				continue
			}
			entry.snapshotPath = filepath.Join(dir, child+".json")
			entry.updated = info.ModTime().UnixNano()
			if live, err := readLiveSession(dir, child); err == nil && live != nil {
				entry.State = live.State
				if live.Model != nil {
					entry.LiveModel = *live.Model
				}
			}
			if depth < maxChildDepth {
				entry.Agents = liveAgents(childRoot, dir, child, entry.Address, depth+1)
			}
			break
		}
		agents = append(agents, entry)
	}
	return agents
}

// AgentRoster returns children belonging to this open root. Within each branch,
// working children come first, then the most recently updated conversations.
func (s *Session) AgentRoster() []LiveAgent {
	s.mu.Lock()
	path, id := s.path, s.id
	hasChildren := len(s.state.Children) > 0
	s.mu.Unlock()
	if !hasChildren || path == "" {
		return nil
	}
	bucket := filepath.Dir(path)
	root := filepath.Dir(filepath.Dir(bucket))
	rows := liveAgents(root, bucket, id, id, 1)
	sortAgentRoster(rows)
	return rows
}
func sortAgentRoster(rows []LiveAgent) {
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].State != rows[j].State {
			return rows[i].State == "working"
		}
		return rows[i].updated > rows[j].updated
	})
	for i := range rows {
		sortAgentRoster(rows[i].Agents)
	}
}

// AgentDisplayLabels holds the agent-list labels from one saved generation.
type AgentDisplayLabels struct {
	Title, Purpose, Model, Effort, Profile, Outcome string
	info                                            os.FileInfo
}

func (a LiveAgent) DisplayLabels(previous AgentDisplayLabels) AgentDisplayLabels {
	f, err := openSnapshotFile(a.snapshotPath)
	if err != nil {
		return AgentDisplayLabels{}
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return AgentDisplayLabels{}
	}
	if previous.info != nil && os.SameFile(previous.info, info) && previous.info.ModTime() == info.ModTime() && previous.info.Size() == info.Size() {
		return previous
	}
	state, err := decodeSnapshot(f, a.ID)
	if err != nil {
		return AgentDisplayLabels{}
	}
	work := state.childWork()
	labels := AgentDisplayLabels{Title: state.currentTitle(), Purpose: work.Purpose, Outcome: work.Outcome, Effort: state.Effort, info: info}
	if p := state.AgentProfile; p != nil {
		labels.Profile, labels.Model = p.Name, p.Model
		if labels.Effort == "" {
			labels.Effort = p.Effort
		}
	}
	if state.Model != nil {
		labels.Model = state.Model.ID
	}
	return labels
}

// Transcript reads an immutable snapshot without acquiring the child's writer
// lock. Atomic replacement gives each saved generation its own file identity.
func (a LiveAgent) Transcript(previous os.FileInfo) (os.FileInfo, []model.Message, []Operation, error) {
	f, err := openSnapshotFile(a.snapshotPath)
	if err != nil {
		return nil, nil, nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, nil, err
	}
	if previous != nil && os.SameFile(previous, info) && previous.ModTime() == info.ModTime() && previous.Size() == info.Size() {
		return previous, nil, nil, nil
	}
	state, err := decodeSnapshot(f, a.ID)
	if err != nil {
		return nil, nil, nil, err
	}
	return info, state.Messages, state.Operations, nil
}
