package workspace

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gx/internal/filelock"
	"gx/internal/gateway"
	"gx/internal/profile"
)

var errMutationChanged = errors.New("file or parent directory changed after preview; request a new edit")

type mutationID struct{ device, inode uint64 }
type mutationEntry struct {
	path    string
	id      mutationID
	present bool
}

func inspectMutationEntry(path string, directory bool) (mutationEntry, error) {
	entry := mutationEntry{path: path}
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return entry, nil
	}
	if err != nil {
		return entry, err
	}
	if (directory && !info.IsDir()) || (!directory && !info.Mode().IsRegular()) {
		return entry, fmt.Errorf("unexpected file type for mutation target %s", path)
	}
	entry.id, err = mutationIdentity(path, info)
	entry.present = err == nil
	return entry, err
}

// File mutations normalize ".." before resolving directories and retain the final
// entry so preparation can reject a symlink in place of a regular file.
func (w *Workspace) resolveToolTarget(tool, raw string) (string, error) {
	if tool != "write_file" && tool != "edit_file" {
		return w.resolve(raw)
	}
	path := filepath.FromSlash(strings.Trim(raw, " \t\r\n"))
	if path == "" {
		return "", errors.New("empty mutation path")
	}
	explicit := filepath.IsAbs(path)
	if strings.HasPrefix(path, "~") {
		if path != "~" && !strings.HasPrefix(path, "~"+string(filepath.Separator)) {
			return "", errors.New("invalid home-relative path")
		}
		home, err := os.UserHomeDir()
		if err != nil || !filepath.IsAbs(home) {
			return "", errors.New("cannot expand ~ without an absolute home directory")
		}
		path = filepath.Join(home, strings.TrimPrefix(path, "~"))
		explicit = true
	}
	if !explicit {
		if filepath.VolumeName(path) != "" {
			return "", errors.New("drive-relative path is ambiguous")
		}
		path = filepath.Join(w.Root, path)
	}
	path = filepath.Clean(path)
	_, localIntent := w.relative(path)
	parent, err := w.resolve(filepath.Dir(path))
	if err != nil {
		return "", err
	}
	target := filepath.Join(parent, filepath.Base(path))
	if _, inside := w.relative(target); !explicit && localIntent && !inside {
		return "", errors.New("mutation path resolves outside the workspace")
	}
	return target, nil
}

// Entries run from the target through its parent directories to the traversal anchor.
func (a *Action) prepareMutationEntries() error {
	path := a.Target
	anchor := a.workspace.Root
	if _, ok := relativeTo(anchor, path); !ok {
		anchor = filepath.VolumeName(path) + string(filepath.Separator)
	}
	for {
		entry, err := inspectMutationEntry(path, len(a.mutationEntries) > 0)
		if err != nil {
			return err
		}
		a.mutationEntries = append(a.mutationEntries, entry)
		parent := filepath.Dir(path)
		if path == anchor || path == parent {
			break
		}
		path = parent
	}
	if len(a.mutationEntries) < 2 {
		return fmt.Errorf("cannot edit directory %s", a.Target)
	}
	return nil
}

func checkMutationEntry(entry mutationEntry, directory bool) error {
	actual, err := inspectMutationEntry(entry.path, directory)
	if err != nil {
		return err
	}
	if actual != entry {
		return errMutationChanged
	}
	return nil
}

func checkMutationEntries(entries []mutationEntry) error {
	for i := len(entries) - 1; i >= 0; i-- {
		if err := checkMutationEntry(entries[i], i != 0); err != nil {
			return err
		}
	}
	return nil
}

func prepareEditDirectories(entries []mutationEntry) ([]mutationEntry, error) {
	entries = slices.Clone(entries)
	for i := len(entries) - 1; i >= 1; i-- {
		entry := entries[i]
		if err := checkMutationEntry(entry, true); err != nil {
			return nil, err
		}
		if !entry.present {
			if err := os.Mkdir(entry.path, 0755); err != nil {
				return nil, err
			}
			var err error
			entries[i], err = inspectMutationEntry(entry.path, true)
			if err != nil {
				return nil, err
			}
			if !entries[i].present {
				return nil, errMutationChanged
			}
			if err = filelock.SyncDir(filepath.Dir(entry.path)); err != nil {
				return nil, err
			}
		}
	}
	return entries, checkMutationEntry(entries[0], false)
}

func digestField(text string) string {
	sum := sha256.Sum256([]byte(text))
	return string(sum[:])
}

var ErrMutationPolicyDenied = errors.New("mutation denied by configured policy")

// The file, its immediate parent, and every directory the write creates
// are separate permission targets. Existing ancestors are traversal only.
func (a *Action) mutationPermissionEntries() []mutationEntry {
	for i, entry := range a.mutationEntries {
		if i > 1 && entry.present {
			return a.mutationEntries[:i]
		}
	}
	return a.mutationEntries
}

// SameMutationPreview compares the proposed edit and the filesystem objects it
// was prepared against, including the directories used to reach its target.
func (a *Action) SameMutationPreview(b *Action) bool {
	return a.Edit != nil && b.Edit != nil && *a.Edit == *b.Edit &&
		a.Target == b.Target && a.Instructions == b.Instructions && slices.Equal(a.ScopedRules, b.ScopedRules) &&
		slices.Equal(a.mutationEntries, b.mutationEntries)
}

// MutationGrantRoot returns the directory enclosing every prepared permission
// target. A missing ancestor also needs authority to create its directory entry.
func (a *Action) MutationGrantRoot() string {
	entries := a.mutationPermissionEntries()
	if len(entries) < 2 {
		return ""
	}
	parent := entries[len(entries)-1]
	if parent.present {
		return parent.path
	}
	return filepath.Dir(parent.path)
}

func (a *Action) MutationRuleDecision(rules profile.PermissionRules, granted func(string) bool) string {
	entries := a.mutationPermissionEntries()
	if len(entries) == 0 || (len(rules) == 0 && granted == nil) {
		return ""
	}
	decision := "allow"
	for _, entry := range entries {
		path, _ := a.workspace.relative(entry.path)
		rule := rules.BuiltinDecision(a.Call.Name, path)
		if rule == "deny" {
			return "deny"
		}
		if granted != nil && granted(entry.path) {
			continue
		}
		switch rule {
		case "ask":
			decision = "ask"
		case "":
			if decision == "allow" {
				decision = ""
			}
		}
	}
	return decision
}

// MutationPermissionFields follows the order of fx's prepared-file permission contract.
func (a *Action) MutationPermissionFields() []string {
	if a.Edit == nil || len(a.mutationEntries) < 2 {
		return nil
	}
	kind := strings.TrimSuffix(a.Call.Name, "_file")
	fields := []string{"fx-permission-state-file-v1", a.Call.Name, digestField(a.Call.Arguments), a.Target, kind}
	if a.Edit.Created {
		fields = append(fields, "preimage-absent")
	} else {
		fields = append(fields, "preimage-present", digestField(a.Edit.Before))
	}
	fields = append(fields, digestField(a.Edit.After))
	for i, entry := range a.mutationPermissionEntries() {
		role, disposition, typ := "target", "target_entry", "file"
		if i != 0 {
			role, disposition, typ = "parent", "existing_parent", "directory"
			if !entry.present {
				disposition = "create_parent"
			}
		}
		fields = append(fields, entry.path, role, disposition)
		if entry.present {
			fields = append(fields, string(binary.BigEndian.AppendUint64(nil, entry.id.device)), string(binary.BigEndian.AppendUint64(nil, entry.id.inode)), typ)
		} else {
			fields = append(fields, "identity-absent")
		}
	}
	return fields
}

func (a *Action) MutationPermissionLabel() string {
	path := a.rawPath
	if _, inside := a.workspace.relative(a.Target); !inside {
		path = a.Target
	}
	before := "absent"
	if !a.Edit.Created {
		before = fmt.Sprintf("%x", digestField(a.Edit.Before)[:8])
	}
	return fmt.Sprintf("%s %s preimage=%s after=%x", a.Call.Name, gateway.SafeLine(path), before, digestField(a.Edit.After)[:8])
}
