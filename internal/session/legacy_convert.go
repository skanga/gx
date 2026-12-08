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
// Leave the source available to fx, including files gx cannot represent.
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
	for _, entry := range entries {
		id := entry.Name()
		if !entry.IsDir() || !validID(id) {
			continue
		}
		converted, err := convertLegacyRoot(root, base, id, &report)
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
	return report, nil
}

func convertLegacyRoot(root, base, id string, report *ConversionReport) (bool, error) {
	journal := filepath.Join(base, "v2", id)
	if err := checkStoreDirectory(journal); err != nil {
		return false, err
	}
	if _, err := os.Lstat(journal); err == nil {
		_, _, err = projectFXTurns(journal, id, nil, func(fxRecord, string, json.RawMessage) error { return nil })
		return false, err
	} else if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	source := filepath.Join(base, id)
	meta, err := readLegacyHeader(source, id)
	if err != nil {
		return false, fmt.Errorf("session.json can't be read in any format this fx knows (%s)", conversionHeaderError(err))
	}
	if meta.Child {
		if reason := legacyChildKeptReason(base, id); reason != "" {
			report.Kept = append(report.Kept, KeptSession{id, reason})
		}
		return false, nil
	}
	if !filepath.IsAbs(meta.Origin) || !filepath.IsAbs(meta.Workspace) {
		return false, ErrInvalidSessionFormat
	}
	// A published native snapshot may already be in use. Read it without
	// taking the writer lease, just as the session inspector would.
	dir, err := sessionDir(root, meta.Origin)
	if err != nil {
		return false, err
	}
	f, err := openSnapshotFile(filepath.Join(dir, id+".json"))
	if err == nil {
		defer f.Close()
		_, err = decodeSnapshot(f, id)
		return false, err
	}
	if !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	s, fresh, err := openV1Conversation(root, meta.Workspace, id, source, false, report)
	if err != nil {
		return false, err
	}
	return fresh, s.Close()
}

func conversionHeaderError(err error) string {
	if errors.Is(err, ErrInvalidSessionFormat) || errors.Is(err, ErrUnsupportedVersion) {
		return "InvalidSessionFormat"
	}
	return err.Error()
}

func legacyChildKeptReason(base, id string) string {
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
	parent := owner.Parent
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
		return fmt.Sprintf("its parent session %s is gone, so no fx opens it", parent)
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
	seen := map[string]bool{}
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
			file := folder + "/" + entry.Name()
			seen[file] = true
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
			if ref.name != "" && !ref.available && !seen[file] {
				family.omit(id, file, "unavailable", "it is missing or not what its result records")
				seen[file] = true
			}
		}
	}
	return nil
}
