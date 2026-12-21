package session

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"gx/internal/jsonwire"
)

// ErrMovedFilesUnavailable means the session's converted-file map could
// not be accessed. A missing or damaged map is optional and is skipped.
var ErrMovedFilesUnavailable = errors.New("converted session file map unavailable")

// fx conversion keeps old handles in turns and appends the map to their
// content-addressed blobs later in the journal.
type fxArtifacts struct {
	dir   string
	moved map[string]string
}

func (a *fxArtifacts) loadMoved(raw json.RawMessage) error {
	if raw == nil {
		return nil
	}
	var ref struct{ Map string }
	if json.Unmarshal(raw, &ref) != nil || !validArtifactDigest(ref.Map) {
		return ErrInvalidSessionFormat
	}
	a.moved = map[string]string{}
	data, err := readFXBlob(a.dir, ref.Map, 512<<20)
	if errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrInvalidSessionFormat) {
		// fx treats a missing or corrupt map as loss of the old handles.
		return nil
	}
	if err != nil {
		return errors.Join(ErrMovedFilesUnavailable, err)
	}
	if !jsonwire.Valid(data) || json.Unmarshal(data, &a.moved) != nil || a.moved == nil {
		return ErrInvalidSessionFormat
	}
	for key, digest := range a.moved {
		if len(key) > 256 || !validArtifactDigest(digest) {
			return ErrInvalidSessionFormat
		}
	}
	return nil
}

func validArtifactDigest(s string) bool {
	if len(s) != 64 {
		return false
	}
	for _, c := range []byte(s) {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// All callers verify the returned digest against the bytes they read. The map
// key is only used for lookup. Only a validated digest can select a blob.
func (a fxArtifacts) locate(folder, name, digest string) (string, string, error) {
	if a.moved != nil && folder != "blobs" {
		hash, found := a.moved[folder+"/"+name]
		if !found || !strings.HasPrefix(hash, digest) {
			return "", "", os.ErrNotExist
		}
		folder, name, digest = "blobs", hash, hash
	}
	dir := a.dir
	for _, part := range strings.Split(folder, "/") {
		dir = filepath.Join(dir, part)
		if err := checkStoreDirectory(dir); err != nil {
			return "", "", err
		}
	}
	return filepath.Join(dir, name), digest, nil
}

// Moved downloads retain their pre-conversion handles. Store a verified copy
// in the native session so removing the fx journal cannot break lookups.
func (a fxArtifacts) copyWebArtifacts(s *Session, state *snapshot) error {
	for key, hash := range a.moved {
		handle, found := strings.CutPrefix(key, "artifacts/web-fetch/")
		if !found || !validFXWebHandle(handle) {
			continue
		}
		if webArtifactName.MatchString(handle) && !strings.HasPrefix(handle, "artifact-"+hash+".") {
			continue
		}
		data, err := readFXBlob(a.dir, hash, 50<<20)
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrInvalidSessionFormat) {
			continue
		}
		if err != nil {
			return err
		}
		dir, err := s.webArtifactDir()
		if err != nil {
			return err
		}
		if _, err := saveContentFileAt(filepath.Join(dir, hash), data, sha256.Sum256(data), 0400); err != nil {
			return err
		}
		if !webArtifactName.MatchString(handle) {
			if state.MovedWebArtifacts == nil {
				state.MovedWebArtifacts = make(map[string]string)
			}
			state.MovedWebArtifacts[handle] = hash
		}
	}
	return nil
}

// fx can replace an unfinished turn from recovery.json and still publish
// its old command and result handles in moved_files.
func (a fxArtifacts) restoreMovedOutputs(s *Session, state *snapshot) error {
	if len(a.moved) == 0 {
		return nil
	}
	known := map[string]bool{}
	for _, op := range state.Operations {
		r := op.Legacy
		if r == nil {
			continue
		}
		if r.HasBody && r.ResultMetadata != nil {
			known["tool-results/"+r.Handle] = true
		}
		if r.ReplayFile != "" {
			known["logs/commands/"+r.Replay] = true
		}
	}
	out := legacyRecoveredOutputs{}
	for key, digest := range a.moved {
		if known[key] {
			continue
		}
		if name, ok := strings.CutPrefix(key, "tool-results/"); ok {
			match := legacyResultName.FindStringSubmatch(name)
			if match == nil || !strings.HasPrefix(digest, match[1]) {
				continue
			}
			data, err := readFXBlob(a.dir, digest, 8<<20)
			if errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrInvalidSessionFormat) {
				continue
			}
			if err != nil {
				return err
			}
			if !utf8.Valid(data) {
				continue
			}
			if out.Results == nil {
				out.Results = make(map[string]string)
			}
			out.Results[name] = string(data)
		} else if name, ok := strings.CutPrefix(key, "logs/commands/"); ok && legacyReplayName.MatchString(name) {
			r := legacyToolResult{Replay: name}
			if err := s.importLegacyReplay(a, &r); err != nil {
				return err
			}
			if r.ReplayFile == "" {
				continue
			}
			if out.Replays == nil {
				out.Replays = make(map[string]string)
			}
			out.Replays[name] = r.ReplayFile
		}
	}
	if len(out.Results)+len(out.Replays) > 0 {
		// The map is published at conversion. Earlier forks see their own ledger.
		for i := len(state.Messages) - 1; i >= 0; i-- {
			if state.Messages[i].Role == "user" {
				out.PromptIndex = i
				break
			}
		}
		state.RecoveredOutputs = &out
	}
	return nil
}
