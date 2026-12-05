package session

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gx/internal/filelock"
)

type LiveSession struct {
	ID        string   `json:"id"`
	Title     string   `json:"title"`
	Workspace string   `json:"workspace_root"`
	Model     *string  `json:"saved_model"`
	State     string   `json:"state"`
	PID       int      `json:"pid"`
	Created   int64    `json:"created_at_ms"`
	Updated   int64    `json:"updated_at_ms"`
	Agents    []string `json:"agents"`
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
	row := LiveSession{ID: s.id, Title: "Untitled session", Workspace: s.state.workspace(), State: "idle", PID: os.Getpid(), Created: now, Updated: now, Agents: []string{}}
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
			f, err := openForListing(filepath.Join(bucket, entry.Name()))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			var record liveRecord
			err = json.NewDecoder(f).Decode(&record)
			f.Close()
			if err != nil || record.ID != id || !strings.HasPrefix(record.Lease, id+".owner-") || filepath.Base(record.Lease) != record.Lease {
				continue
			}
			held, err := filelock.Held(filepath.Join(bucket, record.Lease))
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			if held && (all || record.Workspace == repo) {
				rows = append(rows, record.LiveSession)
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
