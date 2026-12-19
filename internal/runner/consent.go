package runner

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"gx/internal/filelock"
	"gx/internal/jsonwire"
	"gx/internal/safepath"
)

type consentRecord struct {
	Version int    `json:"version"`
	Team    string `json:"team_id"`
	Project string `json:"project_id"`
	Time    string `json:"confirmed_at"`
}

func consentKey(root, user string) (string, error) {
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", err
	}
	canonical, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(user + "\n" + canonical))
	return fmt.Sprintf("%x", sum[:8]), nil
}

func readBounded(path string, limit int64) ([]byte, error) {
	f, err := safepath.Open(path, false)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(b)) > limit {
		return nil, errors.New("file exceeds size limit")
	}
	return b, err
}

func hasConsent(storage, root string, d Destination) bool {
	key, err := consentKey(root, d.UserID)
	if err != nil {
		return false
	}
	storage, err = filepath.EvalSymlinks(storage)
	if err != nil {
		return false
	}
	data, err := readBounded(filepath.Join(storage, "sandbox", "state", key, "consent.json"), 4096)
	if err != nil || !jsonwire.Valid(data) || !jsonwire.ValidWithinDepth(string(data), 2) {
		return false
	}
	var fields map[string]json.RawMessage
	var rec consentRecord
	if json.Unmarshal(data, &fields) != nil || len(fields) != 4 || fields["version"] == nil || fields["team_id"] == nil || fields["project_id"] == nil || fields["confirmed_at"] == nil || json.Unmarshal(data, &rec) != nil {
		return false
	}
	return rec.Version == 1 && boundedName(rec.Team, 256) && boundedName(rec.Project, 256) && boundedName(rec.Time, 64) && rec.Team == d.TeamID && rec.Project == d.ProjectID
}

func sameIDs(a, b *Destination) bool {
	return a != nil && b != nil && a.TeamID == b.TeamID && a.UserID == b.UserID && a.ProjectID == b.ProjectID
}

var errChanged = errors.New("gx did not run this command: ~/.gx/sandbox/config.json changed since gx started. Restart gx to use it.")

func (cfg Config) saveConsent(ctx context.Context, storage, root string, loaded *Destination, d Destination) error {
	storage, err := filepath.EvalSymlinks(storage)
	if err != nil {
		return err
	}
	key, err := consentKey(root, d.UserID)
	if err != nil {
		return err
	}
	path := filepath.Join(storage, "sandbox", "config.json")
	parent, err := safepath.Open(storage, true)
	if err != nil {
		return err
	}
	defer parent.Close()
	dir, err := consentDir(parent, "sandbox")
	if err != nil {
		return err
	}
	defer dir.Close()
	lock, err := lockRunnerFile(ctx, dir, "config.lock")
	if err != nil {
		return err
	}
	defer lock.Close()
	if err := ctx.Err(); err != nil {
		return err
	}
	current := Config{}
	fields := map[string]json.RawMessage{}
	data, err := readBounded(path, maxConfigBytes)
	if err == nil {
		home, _ := os.UserHomeDir()
		current, err = parseConfig(data, home)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(data, &fields); err != nil {
			return err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if effectiveFingerprint(cfg) != effectiveFingerprint(current) {
		return errChanged
	}
	if current.Remote != nil && !sameIDs(current.Remote, loaded) {
		if !sameIDs(current.Remote, &d) {
			return errChanged
		}
		d = *current.Remote
	} else {
		value, err := json.Marshal(d)
		if err != nil {
			return err
		}
		fields["remote"] = value
		raw, err := json.MarshalIndent(fields, "", "  ")
		if err != nil {
			return err
		}
		if len(raw)+1 > maxConfigBytes {
			return setupFailure("write", "config exceeds size limit")
		}
		if err := replaceRecord(dir, "config.json", append(raw, '\n')); err != nil {
			return err
		}
	}
	if cfg.current != nil {
		cfg.current.Store(&d)
	}
	state, err := consentDir(dir, "state")
	if err != nil {
		return err
	}
	defer state.Close()
	repo, err := consentDir(state, key)
	if err != nil {
		return err
	}
	defer repo.Close()
	record := consentRecord{1, d.TeamID, d.ProjectID, time.Now().UTC().Format(time.RFC3339)}
	b, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return replaceRecord(repo, "consent.json", append(b, '\n'))
}

// A missing file and an object containing only remote have the same policy.
func effectiveFingerprint(c Config) [32]byte {
	if c.fingerprint == ([32]byte{}) {
		return sha256.Sum256([]byte("{}"))
	}
	return c.fingerprint
}

// fx and gx serialize writers with the same advisory lock next to config.json.
func lockRunnerFile(ctx context.Context, dir *os.File, name string) (*os.File, error) {
	wait, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	tick := time.NewTicker(15 * time.Millisecond)
	defer tick.Stop()
	for {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		f, err := tryRunnerLock(dir, name)
		if !errors.Is(err, filelock.ErrBusy) {
			return f, err
		}
		select {
		case <-wait.Done():
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			if name == "config.lock" {
				return nil, setupFailure("write", "config lock busy")
			}
			return nil, errors.New("another remote run in this repository did not finish its file sync within 60 s")
		case <-tick.C:
		}
	}
}
