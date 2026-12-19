package session

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"time"

	"gx/internal/capture"
)

type captureJob struct {
	done   chan struct{}
	cancel context.CancelFunc
}

func startCaptureJob(run func(context.Context)) *captureJob {
	ctx, cancel := context.WithCancel(context.Background())
	job := &captureJob{done: make(chan struct{}), cancel: cancel}
	go func() {
		defer close(job.done)
		defer cancel()
		run(ctx)
	}()
	return job
}

func (j *captureJob) finish() {
	if j == nil {
		return
	}
	select {
	case <-j.done:
	case <-time.After(3 * time.Second):
		j.cancel()
		<-j.done
	}
}

// StartCaptureMaintenance lets the provider and tools continue while storage
// is reclaimed. Close joins the worker before releasing this session's lease.
func (s *Session) StartCaptureMaintenance(profile string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.captureMaintenance != nil {
		select {
		case <-s.captureMaintenance.done:
		default:
			return
		}
	}
	id := s.id
	s.captureMaintenance = startCaptureJob(func(parent context.Context) {
		ctx, cancel := context.WithTimeout(parent, 30*time.Second)
		defer cancel()
		_ = capture.Maintain(ctx, profile, id, func() ([]capture.SessionLease, error) { return captureLeases(ctx, profile) })
	})
}

// Include lock-only sessions: a new writer can own its lease before its first
// prompt exists on disk. Child sessions have their own nested catalog roots.
func captureLeases(ctx context.Context, root string) ([]capture.SessionLease, error) {
	var leases []capture.SessionLease
	profiles := []string{root}
	for len(profiles) > 0 {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		profile := profiles[len(profiles)-1]
		profiles = profiles[:len(profiles)-1]
		base, err := sessionCatalogDir(profile)
		if err != nil {
			return nil, err
		}
		dirs, err := catalogBuckets(base)
		if err != nil {
			return nil, err
		}
		for _, dir := range dirs {
			files, err := os.ReadDir(dir)
			if err != nil {
				return nil, err
			}
			ids := map[string]bool{}
			for _, file := range files {
				name := file.Name()
				ext := filepath.Ext(name)
				id := strings.TrimSuffix(name, ext)
				if (ext != ".json" && ext != ".lock") || !validID(id) {
					continue
				}
				if !file.Type().IsRegular() {
					return nil, ErrUnsafeRecoveryPath
				}
				ids[id] = ids[id] || ext == ".json"
			}
			for id, exists := range ids {
				leases = append(leases, capture.SessionLease{ID: id, Lock: filepath.Join(dir, id+".lock"), Exists: exists})
			}
		}
		children := filepath.Join(profile, "session-files")
		if err := checkStoreDirectory(children); err != nil {
			return nil, err
		}
		entries, err := os.ReadDir(children)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		for _, entry := range entries {
			if !entry.IsDir() || !validID(entry.Name()) {
				continue
			}
			dir, err := childProfile(profile, entry.Name(), false)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if err != nil {
				return nil, err
			}
			profiles = append(profiles, dir)
		}
	}
	return leases, nil
}
