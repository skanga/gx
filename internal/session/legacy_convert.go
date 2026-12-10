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
	Kind       string            `json:"kind"`
	Converted  int               `json:"converted"`
	Busy       int               `json:"busy"`
	Unreadable int               `json:"unreadable"`
	Error      string            `json:"error,omitempty"`
	Skipped    []ConversionIssue `json:"skipped"`
	LeftOut    []ConversionFile  `json:"left_out"`
	Kept       []KeptSession     `json:"kept"`
}

// ConvertLegacySessions imports v1 families in their recorded workspaces.
// Remove a source only when its imported snapshot records a matching fingerprint.
func ConvertLegacySessions(root string) (ConversionReport, error) {
	report := ConversionReport{Kind: "sessions_convert", Skipped: []ConversionIssue{}, LeftOut: []ConversionFile{}, Kept: []KeptSession{}}
	base, err := sessionCatalogDir(root)
	if err != nil {
		return report, err
	}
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
		if reason := cleanOrDescribeLegacyChild(base, child.ID); reason != "" {
			report.Kept = append(report.Kept, KeptSession{child.ID, reason})
		}
	}
	return report, nil
}

func convertLegacyRoot(root, base, id string, buckets []string, report *ConversionReport) (bool, error) {
	journal := filepath.Join(base, "v2", id)
	if err := checkStoreDirectory(journal); err != nil {
		return false, err
	}
	if _, err := os.Lstat(journal); err == nil {
		var fingerprint string
		observe := func(r fxRecord) error {
			if r.Kind == "set" && r.Key == "v1_source" {
				fingerprint = ""
				var source struct {
					Fingerprint string
					LeftOut     []json.RawMessage `json:"left_out"`
					Total       uint64            `json:"left_out_total"`
				}
				if json.Unmarshal(r.Value, &source) == nil && source.Total == 0 && len(source.LeftOut) == 0 {
					fingerprint = source.Fingerprint
				}
			}
			return nil
		}
		_, _, err = projectFXTurns(journal, id, observe, func(fxRecord, string, json.RawMessage) error { return nil })
		if err == nil {
			cleanLegacyRoot(filepath.Join(base, id), filepath.Dir(base), "", fingerprint, nil)
		}
		return false, err
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	source := filepath.Join(base, id)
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
	meta, err := readLegacyMemberHeader(source, id, true)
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
	if meta.Child {
		report.Kept = append(report.Kept, KeptSession{ID: id})
		return false, nil
	}
	if !filepath.IsAbs(meta.Origin) || !filepath.IsAbs(meta.Workspace) {
		return false, ErrInvalidSessionFormat
	}
	s, fresh, err := openV1Conversation(root, meta.Workspace, id, source, false, report)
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

func legacyOwnerID(base, id string) string {
	dir := filepath.Join(base, id, "subagent")
	if err := checkStoreDirectory(dir); err != nil {
		return ""
	}
	var owner struct {
		Parent string `json:"parent_id"`
	}
	for _, name := range []string{"owner.json", "control.json"} {
		f, err := openSnapshotFile(filepath.Join(dir, name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return ""
		}
		owner.Parent = ""
		err = json.NewDecoder(io.LimitReader(f, 512<<10)).Decode(&owner)
		f.Close()
		if err == nil && owner.Parent != "" {
			break
		}
		owner.Parent = ""
	}
	return owner.Parent
}

func cleanOrDescribeLegacyChild(base, id string) string {
	parent := legacyOwnerID(base, id)
	if parent == "" {
		return "it names no parent session, so no fx opens it"
	}
	if !validID(parent) {
		return fmt.Sprintf("its parent session %s is gone, so no fx opens it", parent)
	}
	parentDir := filepath.Join(base, parent)
	if err := checkStoreDirectory(parentDir); err != nil {
		return ""
	}
	header, err := readLegacyHeader(parentDir, parent)
	switch {
	case errors.Is(err, os.ErrNotExist):
		saved, profile, ok := convertedLegacyChild(base, parent, id)
		if !ok {
			return fmt.Sprintf("its parent session %s is gone, so no fx opens it", parent)
		}
		source := filepath.Join(base, id)
		cleanLegacyFamily(source, profile, parent, &saved, 1)
		if _, err := os.Lstat(source); errors.Is(err, os.ErrNotExist) {
			return ""
		}
		switch len(saved.LegacyOmittedFiles) {
		case 0:
			return "fx converted it already, so anything an older fx added since stays only in this folder"
		case 1:
			return fmt.Sprintf("fx converted it already without %s, so this folder keeps it", saved.LegacyOmittedFiles[0])
		default:
			return fmt.Sprintf("fx converted it already without %d of its files, so this folder keeps them", len(saved.LegacyOmittedFiles))
		}
	case err != nil:
		return fmt.Sprintf("its parent session %s can't be read, so it stays with it", parent)
	case header.Child:
		return fmt.Sprintf("it is a subagent of the earlier subagent %s, which no fx opens", parent)
	}
	children, err := readLegacyChildren(filepath.Join(parentDir, "subagent"), parent)
	if err != nil {
		return ""
	}
	for _, child := range children {
		if child.ID == id {
			return ""
		}
	}
	return fmt.Sprintf("its parent %s does not list it, so no fx opens it", parent)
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
