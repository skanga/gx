package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"gx/internal/filelock"
)

type ConversionIssue struct {
	ID     string `json:"id"`
	Error  string `json:"error"`
	Reason string `json:"reason,omitempty"`
}
type ConversionFile struct {
	ID     string `json:"id"`
	Member string `json:"member"`
	File   string `json:"file"`
	Cause  string `json:"cause"`
	Reason string `json:"reason"`
	Bytes  int64  `json:"bytes"`
	Limit  int64  `json:"limit"`
}
type KeptSession struct {
	ID     string `json:"id"`
	Reason string `json:"reason"`
}
type ConversionReport struct {
	SessionDirectory string            `json:"-"`
	Kind             string            `json:"kind"`
	Converted        int               `json:"converted"`
	Busy             int               `json:"busy"`
	Unreadable       int               `json:"unreadable"`
	Error            string            `json:"error,omitempty"`
	Skipped          []ConversionIssue `json:"skipped"`
	LeftOut          []ConversionFile  `json:"left_out"`
	Kept             []KeptSession     `json:"kept"`
}

// ConvertLegacySessions imports v1 families in their recorded workspaces.
// Remove a source only when its imported snapshot records a matching fingerprint.
func ConvertLegacySessions(root string) (ConversionReport, error) {
	report := ConversionReport{Kind: "sessions_convert", Skipped: []ConversionIssue{}, LeftOut: []ConversionFile{}, Kept: []KeptSession{}}
	base, err := sessionCatalogDir(root)
	if err != nil {
		return report, err
	}
	report.SessionDirectory = base
	entries, err := os.ReadDir(base)
	if errors.Is(err, os.ErrNotExist) {
		return report, nil
	}
	if err != nil {
		return report, err
	}
	if err := checkStoreDirectory(filepath.Join(base, "v2")); err != nil {
		return report, err
	}
	buckets, err := catalogBuckets(base)
	if err != nil {
		return report, err
	}
	for _, entry := range entries {
		id := entry.Name()
		if !entry.IsDir() || !validID(id) {
			continue
		}
		converted, err := convertLegacyRoot(root, base, id, buckets, &report)
		if err == nil {
			if converted {
				report.Converted++
			}
			continue
		}
		issue := ConversionIssue{ID: id, Error: "InvalidSessionFormat", Reason: err.Error()}
		if errors.Is(err, filelock.ErrBusy) {
			issue.Error = "SessionBusy"
			issue.Reason = ""
			report.Busy++
		} else {
			report.Unreadable++
		}
		if report.Error == "" {
			report.Error = issue.Error
		}
		report.Skipped = append(report.Skipped, issue)
	}
	candidates := report.Kept
	report.Kept = report.Kept[:0]
	for _, child := range candidates {
		if _, err := os.Lstat(filepath.Join(base, child.ID)); err != nil {
			continue
		}
		if reason, _ := describeLegacyChild(base, child.ID, true); reason != "" {
			report.Kept = append(report.Kept, KeptSession{child.ID, reason})
		}
	}
	return report, nil
}

func convertLegacyRoot(root, base, id string, buckets []string, report *ConversionReport) (bool, error) {
	source := filepath.Join(base, id)
	// Renamed snapshots are for discovery only until the upgrade finishes.
	if _, err := os.Lstat(filepath.Join(source, "session.json")); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	meta, headerErr := legacyDiscoveryHeader(source, id)
	if headerErr == nil && meta.Child {
		report.Kept = append(report.Kept, KeptSession{ID: id})
		return false, nil
	}
	journal := filepath.Join(base, "v2", id)
	if err := checkStoreDirectory(journal); err != nil {
		return false, err
	}
	if _, err := os.Lstat(journal); err == nil {
		prior, _, err := readFXConversionSource(journal, id)
		if errors.Is(err, os.ErrNotExist) {
			if _, statErr := os.Lstat(filepath.Join(journal, "log.jsonl")); errors.Is(statErr, os.ErrNotExist) {
				return false, fmt.Errorf("the session %s was deleted from the new store", id)
			}
		}
		if err != nil {
			return false, fmt.Errorf("the new store can't read its copy (%s)", fxConversionError(err))
		}
		if prior.omittedCount() == 0 {
			cleanLegacyRoot(source, filepath.Dir(base), "", prior.Fingerprint, nil)
		}
		return false, nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	// Prefer an existing native session even if the v1 header changed.
	state, err := legacySnapshotFromBuckets(buckets, id)
	if err == nil {
		cleanLegacyFamily(source, filepath.Dir(base), "", &state, 0)
		return false, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	if _, err := os.Lstat(source); errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if errors.Is(headerErr, ErrUnsafeRecoveryPath) {
		if _, e := os.Lstat(filepath.Join(source, "session.json")); errors.Is(e, os.ErrNotExist) {
			return false, nil
		}
		return false, headerErr
	}
	if errors.Is(headerErr, ErrSessionUpdating) {
		// Check syntax for the conversion report only. Never import data
		// from an unfinished upgrade, even when the JSON is complete.
		raw, err := readPendingSnapshot(filepath.Join(source, "session.json"))
		if err == nil && !json.Valid(raw) {
			return false, legacyFormatError("session.json is not valid JSON")
		}
		return false, legacyFormatError("session.json can't be read in any format this fx knows (SessionAuthorityBoundaryUnavailable)")
	}
	err = headerErr
	var missing *os.PathError
	if errors.As(err, &missing) && errors.Is(err, os.ErrNotExist) && missing.Path == filepath.Join(source, "session.json") {
		return false, nil
	}
	var metadataError legacyFormatError
	if errors.As(err, &metadataError) {
		return false, metadataError
	}
	if err != nil {
		return false, fmt.Errorf("session.json can't be read in any format this fx knows (%s)", conversionHeaderError(err))
	}
	if !filepath.IsAbs(meta.Origin) || !filepath.IsAbs(meta.Workspace) {
		return false, ErrInvalidSessionFormat
	}
	s, fresh, err := openV1Conversation(root, meta.Workspace, id, source, false, report)
	if meta.Version <= 2 && errors.Is(err, ErrUnsupportedVersion) {
		// Inline history is part of session.json, so a malformed turn
		// invalidates the document even when its header was readable.
		return false, legacyFormatError("session.json can't be read in any format this fx knows (InvalidSessionFormat)")
	}
	if err != nil {
		return false, err
	}
	if err := s.Close(); err != nil {
		return fresh, err
	}
	cleanLegacyFamily(source, filepath.Dir(base), "", &s.state, 0)
	return fresh, nil
}

func conversionHeaderError(err error) string {
	if errors.Is(err, ErrInvalidSessionFormat) || errors.Is(err, ErrUnsupportedVersion) {
		return "InvalidSessionFormat"
	}
	return err.Error()
}

// owner.json marks a managed child even without a parent ID. Earlier
// control.json files identify children by their string parent_id field.
func legacyOwner(dir string) (string, bool, error) {
	control := filepath.Join(dir, "subagent")
	if err := checkStoreDirectory(control); err != nil {
		return "", false, err
	}
	managed := false
	for _, name := range []string{"owner.json", "control.json"} {
		f, err := openSnapshotFile(filepath.Join(control, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return "", managed, err
		}
		var owner struct {
			Parent *string `json:"parent_id"`
		}
		err = json.NewDecoder(io.LimitReader(f, 512<<10)).Decode(&owner)
		f.Close()
		if name == "owner.json" {
			managed = true
		}
		if err == nil && owner.Parent != nil {
			return *owner.Parent, true, nil
		}
		if err != nil && !managed {
			return "", false, ErrInvalidSessionFormat
		}
	}
	return "", managed, nil
}

func legacyDiscoveryHeader(dir, id string) (legacyHeader, error) {
	if err := checkLegacyAccess(dir, false); err != nil {
		return legacyHeader{}, err
	}
	meta, err := readLegacyMemberHeader(dir, id, true)
	if meta.Child || errors.Is(err, os.ErrNotExist) {
		return meta, err
	}
	_, managed, markerErr := legacyOwner(dir)
	if markerErr != nil {
		return meta, markerErr
	}
	if managed {
		return legacyHeader{Child: true}, nil
	}
	return meta, err
}

// fx names a bounded sample of omitted files and records their full count.
type fxConversionSource struct {
	Fingerprint string `json:"fingerprint"`
	LeftOut     []struct {
		File string `json:"file"`
	} `json:"left_out"`
	Total uint64 `json:"left_out_total"`
}

func (s fxConversionSource) omittedCount() uint64 {
	return max(s.Total, uint64(len(s.LeftOut)))
}

func readFXConversionSource(dir, id string) (fxConversionSource, bool, error) {
	var source fxConversionSource
	if err := checkStoreDirectory(dir); err != nil {
		return source, false, err
	}
	observe := func(r fxRecord) error {
		if r.Kind == "set" && r.Key == "v1_source" {
			var next fxConversionSource
			if json.Unmarshal(r.Value, &next) != nil {
				next = fxConversionSource{}
			}
			source = next
		}
		return nil
	}
	_, root, err := projectFXTurns(dir, id, observe, func(fxRecord, string, json.RawMessage) error { return nil })
	return source, root, err
}

func fxConversionError(err error) string {
	if errors.Is(err, ErrInvalidSessionFormat) {
		return "Corrupt"
	}
	return "Io"
}

func convertedChildReason(count uint64, file string) string {
	if count == 1 && file != "" {
		return fmt.Sprintf("fx converted it already without %s, so this folder keeps it", file)
	}
	if count > 0 {
		return fmt.Sprintf("fx converted it already without %d of its files, so this folder keeps them", count)
	}
	return "fx converted it already, so anything an older fx added since stays only in this folder"
}

func describeLegacyChild(base, id string, cleanup bool) (string, bool) {
	parent, _, err := legacyOwner(filepath.Join(base, id))
	if err != nil {
		return "", false
	}
	var parentReason string
	var missingParent bool
	switch {
	case parent == "":
		parentReason = "it names no parent session, so no fx opens it"
	case !validID(parent):
		parentReason = fmt.Sprintf("its parent session %s is gone, so no fx opens it", parent)
	default:
		dir := filepath.Join(base, parent)
		err := checkStoreDirectory(dir)
		var header legacyHeader
		if err == nil {
			header, err = legacyDiscoveryHeader(dir, parent)
		}
		switch {
		case errors.Is(err, os.ErrNotExist):
			missingParent = true
		case err != nil:
			parentReason = fmt.Sprintf("its parent session %s can't be read, so it stays with it", parent)
		case header.Child:
			parentReason = fmt.Sprintf("it is a subagent of the earlier subagent %s, which no fx opens", parent)
		default:
			// A child of a remaining root is counted for omissions but is not a stray.
			if cleanup {
				return "", false
			}
		}
	}

	dir := filepath.Join(base, "v2", id)
	source, _, err := readFXConversionSource(dir, id)
	if err == nil {
		var file string
		if len(source.LeftOut) == 1 {
			file = source.LeftOut[0].File
		}
		if parentReason == "" && !missingParent {
			return "", source.omittedCount() > 0
		}
		return convertedChildReason(source.omittedCount(), file), source.omittedCount() > 0
	}
	if !errors.Is(err, os.ErrNotExist) {
		if parentReason == "" && !missingParent {
			return "", false
		}
		return fmt.Sprintf("fx can't read its converted copy (%s), so this folder stays as it is", fxConversionError(err)), false
	}
	if parentReason != "" {
		return parentReason, false
	}
	saved, profile, ok := convertedLegacyChild(base, parent, id)
	if ok {
		source := filepath.Join(base, id)
		if !missingParent {
			return "", len(saved.LegacyOmittedFiles) > 0
		}
		if cleanup {
			cleanLegacyFamily(source, profile, parent, &saved, 1)
		}
		if _, err := os.Lstat(source); errors.Is(err, os.ErrNotExist) {
			return "", false
		}
		var file string
		if len(saved.LegacyOmittedFiles) == 1 {
			file = saved.LegacyOmittedFiles[0]
		}
		return convertedChildReason(uint64(len(saved.LegacyOmittedFiles)), file), len(saved.LegacyOmittedFiles) > 0
	}
	if !missingParent {
		return "", false
	}
	if _, root, err := readFXConversionSource(filepath.Join(base, "v2", parent), parent); err == nil {
		if root {
			return fmt.Sprintf("its parent %s does not list it, so no fx opens it", parent), false
		}
		return fmt.Sprintf("it is a subagent of the earlier subagent %s, which no fx opens", parent), false
	}
	return fmt.Sprintf("its parent session %s is gone, so no fx opens it", parent), false
}

func (family *legacyFamilyImport) omit(member, file, cause, reason string) {
	if family.root == "" {
		return
	}
	family.leftOut = append(family.leftOut, ConversionFile{ID: family.root, Member: member, File: file, Cause: cause, Reason: reason, Limit: 512 << 20})
}

func (family *legacyFamilyImport) checkResultFiles(dir, id string, ops []Operation) error {
	const limit = 512 << 20
	// Keep an entry for each file on disk. Its value records whether it has
	// already been reported.
	reported := map[string]bool{}
	for _, folder := range []string{"tool-results", "logs/commands", "artifacts/web-fetch"} {
		path := dir
		for _, part := range strings.Split(folder, "/") {
			path = filepath.Join(path, part)
			if err := checkStoreDirectory(path); err != nil {
				return err
			}
		}
		entries, err := os.ReadDir(path)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		for _, entry := range entries {
			file := folder + "/" + entry.Name()
			reported[file] = false
			if !entry.Type().IsRegular() {
				continue
			}
			info, err := entry.Info()
			if err != nil {
				return err
			}
			if info.Size() <= limit {
				continue
			}
			reported[file] = true
			family.leftOut = append(family.leftOut, ConversionFile{ID: family.root, Member: id, File: file, Cause: "too_large", Reason: fmt.Sprintf("it is %d bytes, more than the %d the new store keeps in one file", info.Size(), limit), Bytes: info.Size(), Limit: limit})
		}
	}
	for _, op := range ops {
		r := op.Legacy
		if r == nil {
			continue
		}
		handle := ""
		if r.ResultMetadata != nil {
			handle = r.Handle
		}
		for _, ref := range []struct {
			folder, name string
			available    bool
		}{{"tool-results", handle, r.HasBody}, {"logs/commands", r.Replay, r.ReplayFile != ""}} {
			file := ref.folder + "/" + ref.name
			// Recovery reports missing evidence. Bulk conversion reports files
			// actually left behind in the source directory.
			alreadyReported, present := reported[file]
			if ref.name != "" && !ref.available && !alreadyReported && (!family.bulk || present) {
				family.omit(id, file, "unavailable", "it is missing or not what its result records")
				reported[file] = true
			}
		}
	}
	return nil
}

func convertedLegacyChild(base, parent, id string) (snapshot, string, bool) {
	buckets, err := catalogBuckets(base)
	if err != nil {
		return snapshot{}, "", false
	}
	root, err := legacySnapshotFromBuckets(buckets, parent)
	if err != nil {
		return snapshot{}, "", false
	}
	for _, child := range legacyFamilyIDs(&root) {
		if child != id {
			continue
		}
		profile, err := childProfile(filepath.Dir(base), parent, false)
		if err != nil {
			break
		}
		catalog, err := sessionCatalogDir(profile)
		if err != nil {
			break
		}
		buckets, err := catalogBuckets(catalog)
		if err != nil {
			break
		}
		state, err := legacySnapshotFromBuckets(buckets, id)
		return state, profile, err == nil && state.ChildWork != nil
	}
	return snapshot{}, "", false
}
