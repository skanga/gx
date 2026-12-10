package session

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

func checkLegacyMemberDir(dir string) error {
	info, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !info.IsDir() || runtime.GOOS != "windows" && info.Mode().Perm()&0022 != 0 {
		return ErrUnsafeRecoveryPath
	}
	return nil
}

func recoverLegacy(root, id string) (RecoveryResult, error) {
	var result RecoveryResult
	base, err := sessionCatalogDir(root)
	if err != nil {
		return result, err
	}
	v2 := filepath.Join(base, "v2")
	if err := checkStoreDirectory(v2); err != nil {
		return result, err
	}
	source := filepath.Join(v2, id)
	if err := checkLegacyMemberDir(source); err == nil {
		return recoverFXJournal(root, source, id)
	} else if !errors.Is(err, os.ErrNotExist) {
		return result, err
	}
	dir := filepath.Join(base, id)
	if err := checkLegacyMemberDir(dir); err != nil {
		return result, err
	}
	// A profile may contain unrelated directories. Require a session file
	// before creating the lock, then decode its contents under the lock.
	entry, err := os.Lstat(filepath.Join(dir, "session.json"))
	if err != nil {
		return result, err
	}
	if !entry.Mode().IsRegular() {
		return result, ErrUnsafeRecoveryPath
	}
	family := legacyFamilyImport{root: id}
	defer family.close()
	if err := family.lockMember(dir); err != nil {
		return result, err
	}
	m, err := readLegacyHeader(dir, id)
	fromManifest := false
	if m.Version == 3 && (errors.Is(err, ErrInvalidSessionFormat) || errors.Is(err, ErrUnsupportedVersion) || errors.Is(err, os.ErrNotExist)) {
		m, err = recoverV3Manifest(dir, id)
		fromManifest = err == nil
	}
	if err != nil {
		return result, err
	}
	if m.Child {
		return result, os.ErrNotExist
	}
	if !filepath.IsAbs(m.Origin) || !filepath.IsAbs(m.Workspace) {
		return result, ErrInvalidSessionFormat
	}
	children, err := readLegacyChildren(filepath.Join(dir, "subagent"), id)
	if err != nil {
		return result, err
	}
	for _, c := range children {
		childDir := filepath.Join(base, c.ID)
		if err := checkLegacyMemberDir(childDir); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return result, err
		}
		if err := family.lockMember(childDir); err != nil {
			return result, err
		}
	}

	// The ordinary replay may materialize an image or command artifact.
	// Keep the validation pass private until the recoverable extent is known.
	tempDir, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return result, err
	}
	scratch, err := os.MkdirTemp(tempDir, "gx-legacy-recovery-*")
	if err != nil {
		return result, err
	}
	defer os.RemoveAll(scratch)
	probe, err := newSavedCopy(scratch, m.Origin)
	if err != nil {
		return result, err
	}
	defer probe.Close()
	var journal *os.File
	if m.Version == 4 {
		journal, err = openSnapshotFile(filepath.Join(dir, "events.jsonl"))
		if err != nil {
			return result, err
		}
		defer journal.Close()
	}
	boundary := int64(0)
	var cut bool
	replay := func(dst *Session) (snapshot, error) {
		state := m.initialSnapshot(m.Workspace)
		if journal == nil {
			err := dst.replayLegacyTurns(&state, fxArtifacts{dir: dir}, restoreLegacyImages, func(emit legacyEventSink) error {
				return m.readInlineTurns(true, func(_ int64, kind string, data json.RawMessage) error { return emit(m.Created, kind, data) })
			})
			return state, err
		}
		if _, err := journal.Seek(0, io.SeekStart); err != nil {
			return state, err
		}
		var reader io.Reader = journal
		if cut {
			reader = io.LimitReader(journal, boundary)
		}
		err := dst.replayLegacyJournal(&state, dir, reader, &boundary, cut)
		return state, err
	}
	if _, err = replay(probe); err != nil {
		if journal == nil || !errors.Is(err, ErrInvalidSessionFormat) {
			return result, err
		}
		if boundary == 0 {
			return result, ErrRecoveryBoundary
		}
		cut = true
	}
	rules, err := readSavedPermissions(filepath.Join(dir, "permissions.json"))
	dropped := err != nil && !errors.Is(err, os.ErrNotExist)
	if !cut && !dropped && !fromManifest {
		return result, ErrRecoveryNotNeeded
	}
	dst, err := newSavedCopy(root, m.Origin)
	if err != nil {
		return result, err
	}
	defer dst.Close()
	state, err := replay(dst)
	if err != nil {
		return result, err
	}
	if rules != nil {
		rules.AfterMessages = len(state.Messages)
		state.SavedPermissions = rules
	}
	if err := (fxArtifacts{dir: dir}).restoreMovedRecords(&state); err != nil {
		return result, err
	}
	if err := family.checkResultFiles(dir, id, state.Operations); err != nil {
		return result, err
	}
	status := "recovered"
	if len(family.leftOut) > 0 {
		status = RecoveryWithUnverifiedArtifacts
	}
	activity := max(state.ActiveAt, time.UnixMilli(m.Created).UnixNano(), int64(1))
	summary := summarize(state, m.Created)
	if err := dst.saveWithSummary(state, activity, summary); err != nil {
		return result, err
	}
	return RecoveryResult{Kind: "session_recovery", SourceID: id, RecoveredID: dst.ID(), Status: status, Turns: summary.Turns, PermissionRulesDropped: dropped}, nil
}
