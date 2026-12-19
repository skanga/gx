package session

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"gx/internal/safepath"
)

// Recovery can read a live writer's journal. Pin the inode and its current
// size, and replay through the last finished turn preceding a damaged frame
// or a missing or corrupt blob. Later appends cannot move this boundary.
func recoverFXJournal(root, dir, id string) (RecoveryResult, error) {
	var result RecoveryResult
	f, err := openSnapshotFile(filepath.Join(dir, "log.jsonl"))
	if err != nil {
		return result, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return result, err
	}
	var offset, end int64
	var forkSeq uint64
	var conversion fxConversionLanguage
	var workspace string
	verified := make(map[string]bool)
	_, _, err = scanFXJournal(io.NewSectionReader(f, 0, st.Size()), st.Size(), id, &offset, func(r fxRecord) error {
		conversion.observe(r)
		switch r.Kind {
		case "session_created":
			if r.Role != "root" {
				return os.ErrNotExist
			}
			workspace = r.Workspace
		case "item", "set":
			return verifyFXRecordBlobs(dir, r, verified)
		case "turn_committed", "turn_interrupted":
			end, forkSeq = offset, r.Seq
		}
		return nil
	})
	if err != nil && !errors.Is(err, ErrInvalidSessionFormat) {
		return result, err
	}
	if workspace == "" {
		return result, os.ErrNotExist
	}
	if end == 0 {
		return result, ErrRecoveryBoundary
	}
	var moved json.RawMessage
	summary, _, err := scanFXJournal(io.NewSectionReader(f, 0, end), end, id, nil, func(r fxRecord) error {
		if r.Kind == "set" && r.Key == "moved_files" {
			moved = r.Value
		}
		return nil
	})
	if err != nil {
		return result, err
	}
	// The recovered root is a new session. Keep the original timestamps
	// on individual turns, but sort the copy by the time it was recovered.
	summary.Created = time.Now().UnixMilli()
	summary.Updated = summary.Created
	if summary.Workspace == "" {
		summary.Workspace = workspace
	}
	dst, err := newSavedCopy(root, summary.Workspace)
	if err != nil {
		return result, err
	}
	defer dst.Close()
	view := fxJournalView{conversion: conversion, dir: dir, bounded: true, file: f, length: end}
	if err := dst.importFXJournal(summary.Workspace, view, summary, fxFamily{forkSeq: forkSeq}, nil, moved); err != nil {
		return result, err
	}
	status := "recovered"
	if !dst.copyRecoverySideFiles(id) {
		status = RecoveryWithUnverifiedArtifacts
	}
	return RecoveryResult{Kind: "session_recovery", SourceID: id, RecoveredID: dst.ID(), Turns: dst.state.restoredHistoryLen(), Status: status}, nil
}

func verifyFXRecordBlobs(dir string, r fxRecord, verified map[string]bool) error {
	for _, digest := range r.Blobs {
		if !verified[digest] {
			if err := verifyRecoveryBlob(dir, digest); err != nil {
				return err
			}
			verified[digest] = true
		}
	}
	return nil
}

func openRecoveryBlob(dir, hash string) (*os.File, error) {
	if !validArtifactDigest(hash) {
		return nil, ErrInvalidSessionFormat
	}
	base := filepath.Join(dir, "blobs")
	if err := checkStoreDirectory(base); err != nil {
		return nil, err
	}
	f, err := openSnapshotFile(filepath.Join(base, hash))
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrInvalidSessionFormat
	}
	return f, err
}

func verifyRecoveryBlob(dir, hash string) error {
	f, err := openRecoveryBlob(dir, hash)
	if err != nil {
		return err
	}
	defer f.Close()
	digest := sha256.New()
	if _, err = io.Copy(digest, f); err != nil {
		return err
	}
	if hex.EncodeToString(digest.Sum(nil)) != hash {
		return ErrInvalidSessionFormat
	}
	return nil
}

// fx keeps hosted terminal and session files outside the journal. The new
// transcript remains recoverable when an individual side file cannot be copied.
func (s *Session) copyRecoverySideFiles(source string) bool {
	family := legacyFamilyImport{root: source}
	complete := true
	for _, folder := range []string{"terminal", "session-files"} {
		base := filepath.Join(s.canonicalProfile, folder)
		parent, err := openRecoveryDirectory(base)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			complete = false
			continue
		}
		from, err := openRecoveryDirectory(filepath.Join(base, source))
		parent.Close()
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			complete = false
			continue
		}
		target, err := ensureFilesDir(filepath.Join(base, s.id))
		if err == nil {
			err = copySessionTree(from, target, folder, 0, &family, source, true)
		}
		from.Close()
		if err != nil {
			complete = false
		}
	}
	return complete && len(family.leftOut) == 0
}

func openRecoveryDirectory(path string) (*os.File, error) {
	dir, err := safepath.Open(path, true)
	if err != nil || runtime.GOOS == "windows" {
		return dir, err
	}
	info, err := dir.Stat()
	if err == nil && info.Mode().Perm() != 0700 {
		err = os.ErrPermission
	}
	if err != nil {
		dir.Close()
		return nil, err
	}
	return dir, nil
}
