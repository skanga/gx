package session

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
)

const replayPrefix = "gx-replay-"

func IsShellReplay(handle string) bool {
	id, ok := strings.CutPrefix(handle, replayPrefix)
	if !ok {
		return false
	}
	id, ok = strings.CutSuffix(id, ".bin")
	return ok && validID(id)
}

func (s *Session) replayDir() string {
	if s.memory {
		return s.tempReplays
	}
	return filepath.Join(filepath.Dir(filepath.Dir(filepath.Dir(s.path))), "shell-replays")
}

// NewShellReplay creates a private blob. Only a handle committed in the
// conversation's shell operation ledger can be opened via OpenShellReplay.
func (s *Session) NewShellReplay() (*os.File, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.memory && s.lock == nil {
		return nil, errors.New("shell replay session is closed")
	}
	if s.memory && s.tempReplays == "" {
		dir, err := os.MkdirTemp("", "gx-shell-replays-")
		if err != nil {
			return nil, err
		}
		s.tempReplays = dir
	}
	dir := s.replayDir()
	if err := ensureDir(dir); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, errors.New("invalid shell replay directory")
	}
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return nil, err
	}
	return os.OpenFile(filepath.Join(dir, replayPrefix+hex.EncodeToString(id[:])+".bin"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
}

func (s *Session) OpenShellReplay(handle string) (*os.File, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if IsShellReplay(handle) {
		for i := len(s.state.Operations) - 1; i >= 0; i-- {
			op := s.state.Operations[i]
			if op.Call.Name != "shell" || op.Status != "completed" {
				continue
			}
			var result struct {
				Handle string `json:"full_output_handle"`
			}
			if json.NewDecoder(strings.NewReader(op.Result)).Decode(&result) == nil && result.Handle == handle {
				dir := s.replayDir()
				info, err := os.Lstat(dir)
				if err != nil {
					return nil, err
				}
				if !info.IsDir() {
					return nil, errors.New("invalid shell replay directory")
				}
				path := filepath.Join(dir, handle)
				f, err := openSnapshotFile(path)
				if err != nil {
					return nil, err
				}
				opened, statErr := f.Stat()
				entry, entryErr := os.Lstat(path)
				parent, dirErr := os.Lstat(dir)
				if statErr != nil || entryErr != nil || dirErr != nil || !entry.Mode().IsRegular() || !os.SameFile(entry, opened) || !os.SameFile(info, parent) {
					f.Close()
					return nil, ErrUnsafeRecoveryPath
				}
				return f, nil
			}
		}
	}
	return nil, errors.New("ResultHandleNotFound: use a shell output handle from this conversation")
}
