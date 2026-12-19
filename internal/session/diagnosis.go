package session

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"

	"gx/internal/filelock"
)

type LegacyProblem struct {
	ID, Reason              string
	GoodTurns, WithoutRules bool
}

const DoctorSessionLimit = 64

type SessionDiagnostics struct {
	Damaged               []string
	NativeFailures        []ConversionIssue
	Truncated             bool
	Saved                 Page
	Directory             string
	Convertible, Retained int
	Kept                  []KeptSession
	Problems              []LegacyProblem
}

// DiagnoseSessions reads all workspaces in the profile. Any files materialized
// by legacy journal replay belong to a disposable copy, as in recovery.
func DiagnoseSessions(ctx context.Context, root, repo string, deep bool) (SessionDiagnostics, error) {
	return DiagnoseSessionsWithProgress(ctx, root, repo, deep, nil)
}

func DiagnoseSessionsWithProgress(ctx context.Context, root, repo string, deep bool, progress func(int, int)) (SessionDiagnostics, error) {
	var d SessionDiagnostics
	dir, canonical, err := location(root, repo)
	if err != nil {
		return d, err
	}
	base := filepath.Dir(dir)
	d.Directory = base
	// Legacy roots are checked below and are not counted as converted sessions.
	noLegacy := []legacyCatalogRow{}
	d.Saved, err = readStoredCatalog(ctx, dir, canonical, true, 0, "", &noLegacy, nil)
	if err != nil {
		return d, err
	}
	total := min(DoctorSessionLimit, len(d.Saved.Sessions))
	for index, saved := range d.Saved.Sessions[:total] {
		if progress != nil {
			progress(index+1, total)
		}
		if err := ctx.Err(); err != nil {
			return d, err
		}
		if saved.fxJournal {
			if err := checkFXJournal(ctx, filepath.Join(base, "v2", saved.ID), saved.ID, deep); err != nil && ctx.Err() == nil && !errors.Is(err, os.ErrNotExist) {
				d.Damaged = append(d.Damaged, saved.ID)
			}
		} else if deep {
			if _, err := Inspect(root, repo, saved.ID, 1); err != nil {
				d.NativeFailures = append(d.NativeFailures, ConversionIssue{ID: saved.ID, Reason: err.Error()})
			}
		}
	}
	entries, err := os.ReadDir(base)
	if errors.Is(err, os.ErrNotExist) {
		return d, nil
	}
	if err != nil {
		return d, err
	}
	buckets, err := catalogBuckets(base)
	if err != nil {
		return d, err
	}
	checked := len(d.Saved.Sessions)
	d.Truncated = checked > DoctorSessionLimit
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return d, err
		}
		id := entry.Name()
		if !entry.IsDir() || !validID(id) || isWorkspaceBucket(id) {
			continue
		}
		member := filepath.Join(base, id)
		if _, err := os.Lstat(filepath.Join(member, "session.json")); errors.Is(err, os.ErrNotExist) {
			if pending, _ := hasPendingAuthority(member); !pending {
				continue
			}
		}
		meta, headerErr := legacyDiscoveryHeader(member, id)
		if meta.Child {
			reason, keeps := describeLegacyChild(base, id, false)
			if reason != "" {
				d.Kept = append(d.Kept, KeptSession{id, reason})
			}
			if keeps {
				d.Retained++
			}
			continue
		}
		if saved, err := legacySnapshotFromBuckets(buckets, id); !errors.Is(err, os.ErrNotExist) {
			if err == nil && len(saved.LegacyOmittedFiles) > 0 {
				d.Retained++
			}
			continue
		}
		if source, _, err := readFXConversionSource(filepath.Join(base, "v2", id), id); !errors.Is(err, os.ErrNotExist) {
			if err == nil && source.omittedCount() > 0 {
				d.Retained++
			}
			continue
		}
		if checked >= DoctorSessionLimit {
			d.Truncated = true
			d.Convertible++
			continue
		}
		checked++
		problem := LegacyProblem{ID: id}
		if headerErr != nil {
			problem.Reason = headerErr.Error()
			if meta.Version == 3 {
				if manifest, err := recoverV3Manifest(member, id); err == nil {
					probe, err := diagnoseLegacyFamily(ctx, base, id, manifest)
					if err != nil {
						return d, err
					}
					problem.GoodTurns = probe.Reason == "" || probe.GoodTurns
					problem.WithoutRules = probe.WithoutRules
				}
			}
		} else {
			problem, err = diagnoseLegacyFamily(ctx, base, id, meta)
			if err != nil {
				return d, err
			}
		}
		if err := ctx.Err(); err != nil {
			return d, err
		}
		if problem.Reason != "" {
			d.Problems = append(d.Problems, problem)
		} else {
			d.Convertible++
		}
	}
	return d, nil
}

func checkFXJournal(ctx context.Context, dir, id string, deep bool) error {
	if err := checkStoreDirectory(dir); err != nil {
		return err
	}
	f, err := openSnapshotFile(filepath.Join(dir, "log.jsonl"))
	if err != nil {
		return err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	seen := make(map[string]bool)
	var folded fxSnapshotFold
	reader := diagnosticReader{ctx, io.LimitReader(f, info.Size())}
	var seq uint64
	var offset int64
	err = readFXFrames(reader, info.Size(), false, func(line []byte) error {
		r, ok := parseFXVerificationRecord(line, seq+1)
		if !ok {
			return ErrInvalidSessionFormat
		}
		r.offset = offset
		seq = r.Seq
		offset += int64(len(line))
		if err := folded.observe(r); err != nil {
			return err
		}
		if deep {
			return verifyFXRecordBlobs(dir, r, seen)
		}
		for _, hash := range r.Blobs {
			if seen[hash] {
				continue
			}
			b, err := openRecoveryBlob(dir, hash)
			if err != nil {
				return err
			}
			b.Close()
			seen[hash] = true
		}
		return nil
	})
	return err
}

func diagnoseLegacyFamily(ctx context.Context, base, id string, meta legacyHeader) (LegacyProblem, error) {
	dir := filepath.Join(base, id)
	problem := LegacyProblem{ID: id}
	temp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		return problem, err
	}
	scratch, err := os.MkdirTemp(temp, "gx-doctor-")
	if err != nil {
		return problem, err
	}
	defer os.RemoveAll(scratch)
	check := func(member string, h legacyHeader) (int64, bool, error) {
		path := filepath.Join(base, member)
		if err := checkLegacyMemberDir(path); err != nil {
			return 0, false, err
		}
		lease, err := openSnapshotFile(filepath.Join(path, "session.lock"))
		if err == nil {
			defer lease.Close()
			if err := filelock.TryShared(lease); err != nil {
				return 0, false, err
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return 0, false, err
		}
		copy, err := newSavedCopy(scratch, h.Origin)
		if err != nil {
			return 0, false, err
		}
		defer copy.Close()
		state := h.initialSnapshot(h.Workspace)
		var boundary int64
		var reader io.Reader
		if h.Version == 4 {
			f, err := openSnapshotFile(filepath.Join(path, "events.jsonl"))
			if err == nil {
				defer f.Close()
				reader = diagnosticReader{ctx, f}
			} else if !errors.Is(err, os.ErrNotExist) {
				return 0, false, err
			}
		}
		if err := copy.replayLegacySource(&state, h, path, reader, &boundary, false); err != nil {
			return boundary, false, err
		}
		if _, err := readSavedPermissions(filepath.Join(path, "permissions.json")); err != nil && !errors.Is(err, os.ErrNotExist) {
			return 0, true, err
		}
		return 0, false, nil
	}
	boundary, rules, err := check(id, meta)
	if errors.Is(err, filelock.ErrBusy) {
		return problem, nil
	}
	if err != nil {
		problem.Reason, problem.GoodTurns, problem.WithoutRules = err.Error(), boundary > 0 && errors.Is(err, ErrInvalidSessionFormat), rules
		return problem, nil
	}
	children, err := readLegacyChildren(filepath.Join(dir, "subagent"), id)
	if err != nil {
		problem.Reason = err.Error()
		return problem, nil
	}
	for _, child := range children {
		if ctx.Err() != nil {
			break
		}
		childDir := filepath.Join(base, child.ID)
		var header legacyHeader
		err := checkLegacyAccess(childDir, true)
		if err == nil {
			header, err = readLegacyHeader(childDir, child.ID)
		}
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err == nil {
			_, _, err = check(child.ID, header)
		}
		if errors.Is(err, filelock.ErrBusy) {
			return problem, nil
		}
		if err != nil {
			var unsafe *LegacyWriteError
			if errors.As(err, &unsafe) {
				problem.Reason = unsafe.Error()
			} else {
				problem.Reason = "subagent " + child.ID + ": " + err.Error()
			}
			break
		}
	}
	return problem, nil
}

type diagnosticReader struct {
	ctx    context.Context
	reader io.Reader
}

func (r diagnosticReader) Read(p []byte) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	return r.reader.Read(p)
}
