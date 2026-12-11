//go:build linux || darwin

package rex

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"unicode/utf8"

	"gx/internal/profile"
)

const initLimit = 1 << 20

type fileView struct {
	text   string
	mode   os.FileMode
	exists bool
}

func readPlain(path string, limit int64) (fileView, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if errors.Is(err, os.ErrNotExist) {
		return fileView{}, nil
	}
	if err != nil {
		return fileView{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return fileView{}, err
	}
	if !info.Mode().IsRegular() || info.Size() > limit {
		return fileView{}, os.ErrInvalid
	}
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(b)) > limit {
		return fileView{}, os.ErrInvalid
	}
	return fileView{string(b), info.Mode().Perm(), true}, err
}

// replace rechecks the observed file before installing new bytes. A new
// destination is linked exclusively so another creator always keeps its file.
func replace(path string, prior, next fileView, limit int64) error {
	dir := filepath.Dir(path)
	current, err := readPlain(path, limit)
	if err != nil {
		return err
	}
	if current != prior {
		return errors.New("Rex configuration changed")
	}
	if !next.exists {
		if !prior.exists {
			return nil
		}
		return os.Remove(path)
	}
	if prior == next {
		return nil
	}
	tmp, err := os.CreateTemp(dir, ".gx-rex-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err = tmp.WriteString(next.text); err == nil {
		err = tmp.Chmod(next.mode)
	}
	if err == nil {
		err = tmp.Sync()
	}
	err = errors.Join(err, tmp.Close())
	if err != nil {
		return err
	}
	if !prior.exists {
		return os.Link(tmp.Name(), path)
	}
	current, err = readPlain(path, limit)
	if err != nil {
		return err
	}
	if current != prior {
		return errors.New("Rex configuration changed")
	}
	return os.Rename(tmp.Name(), path)
}

func (f fileView) withText(text string) fileView {
	if !f.exists {
		f.mode = 0600
	}
	f.text, f.exists = text, true
	return f
}

func (f fileView) editable() bool {
	return !f.exists || f.mode&0200 != 0 && utf8.ValidString(f.text) && !strings.ContainsRune(f.text, 0)
}

func directory(path string) error {
	if err := os.MkdirAll(path, 0700); err != nil {
		return err
	}
	info, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return os.ErrInvalid
	}
	return nil
}

type ruleState struct {
	Added   []string `json:"added"`
	GaveUp  []string `json:"gave_up"`
	Created []string `json:"created_init"`
}

// removeManagedLine works from the current contents during rollback, keeping
// changes made by another writer since gx installed the rule.
func removeManagedLine(path string, original fileView, deleteEmpty bool) error {
	if start, _ := ownedLine(original.text); start < 0 {
		return nil
	}
	next := original.withText(removeLine(original.text))
	if deleteEmpty && next.text == "" {
		next = fileView{}
	}
	return replace(path, original, next, initLimit)
}

func (c client) remove(ctx context.Context, dir string, state *ruleState, initPath string, initFile fileView, modulePath string, module fileView, ours bool) bool {
	if start, _ := ownedLine(initFile.text); start < 0 {
		return false
	}
	if _, err := backup(dir, initFile); err != nil {
		return false
	}
	if removeManagedLine(initPath, initFile, slices.Contains(state.Created, c.config)) != nil {
		return false
	}
	if _, err := os.Lstat(initPath); err == nil {
		c.run(ctx, "config", "check", initPath)
	}
	if ours {
		_ = replace(modulePath, module, fileView{}, maxAnswer)
	}
	c.run(ctx, "config", "reload")
	match := func(s string) bool { return s == c.config }
	state.Added = slices.DeleteFunc(state.Added, match)
	state.Created = slices.DeleteFunc(state.Created, match)
	return true
}

func include(list []string, name string) []string {
	if slices.Contains(list, name) {
		return list
	}
	return append(list, name)
}

func backup(dir string, original fileView) (string, error) {
	if !original.exists {
		return "", nil
	}
	f, err := os.CreateTemp(dir, "init.lua.backup-*")
	if err != nil {
		return "", err
	}
	_, err = f.WriteString(original.text)
	err = errors.Join(err, f.Sync(), f.Close())
	if err != nil {
		os.Remove(f.Name())
		return "", err
	}
	return f.Name(), nil
}

// Install attempts the profile's rule once after the terminal has published a
// folder-based report. Only a newly added, verified rule produces a notice.
func Install(ctx context.Context, storage, workspace, sessions string) bool {
	c, ok := environment(workspace)
	if !ok {
		return false
	}
	prefs, err := profile.ReadLaunchPreferences(storage, workspace)
	enabled := prefs.Enabled(profile.RexResumeRule)
	if err != nil {
		return false
	}
	dir := filepath.Join(storage, "rex")
	if directory(dir) != nil {
		return false
	}
	lock, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_RDWR|os.O_CREATE|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0600)
	if err != nil {
		return false
	}
	defer lock.Close()
	info, err := lock.Stat()
	if err != nil || !info.Mode().IsRegular() || syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) != nil {
		return false
	}
	stateFile := filepath.Join(dir, "state.json")
	priorState, err := readPlain(stateFile, maxAnswer)
	if err != nil {
		return false
	}
	var state ruleState
	if json.Unmarshal([]byte(priorState.text), &state) != nil {
		state = ruleState{}
	}
	save := func() {
		// Persist empty arrays using the same shape as the Rex rule state in fx.
		if state.Added == nil {
			state.Added = []string{}
		}
		if state.Created == nil {
			state.Created = []string{}
		}
		if state.GaveUp == nil {
			state.GaveUp = []string{}
		}
		b, err := json.Marshal(state)
		if err == nil {
			_ = replace(stateFile, priorState, fileView{string(b), 0600, true}, maxAnswer)
		}
	}
	if enabled && (slices.Contains(state.GaveUp, c.config) || c.wait(ctx, false) != noRule) {
		return false
	}
	if ctx.Err() != nil {
		return false
	}
	if info, err := os.Lstat(c.config); err == nil {
		if !info.IsDir() || info.Mode().Perm()&0200 == 0 {
			return false
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return false
	}
	initPath, modulePath := filepath.Join(c.config, "init.lua"), filepath.Join(c.config, "gx.lua")
	initFile, err := readPlain(initPath, initLimit)
	if err != nil || !initFile.editable() {
		return false
	}
	module, moduleErr := readPlain(modulePath, maxAnswer)
	lineStart, _ := ownedLine(initFile.text)
	header, _, _ := strings.Cut(module.text, "\n")
	ours := module.exists && strings.TrimSuffix(header, "\r") == moduleHeader
	if !enabled {
		if c.remove(ctx, dir, &state, initPath, initFile, modulePath, module, moduleErr == nil && ours) {
			save()
		}
		return false
	}
	if moduleErr != nil || module.exists && !ours || strings.Contains(initFile.text, "resume.trust.gx") || lineStart < 0 && (foreignRequire(initFile.text) || slices.Contains(state.Added, c.config)) {
		return false
	}
	if initFile.exists {
		if _, ok := c.run(ctx, "config", "check", initPath); !ok {
			return false
		}
	}
	if ctx.Err() != nil || directory(c.config) != nil {
		return false
	}
	exe, _ := os.Executable()
	newModule := module.withText(ruleModule(exe, sessions))
	newInit := initFile.withText(addLine(initFile.text))
	if len(newModule.text) > maxAnswer || len(newInit.text) > initLimit {
		return false
	}
	if replace(modulePath, module, newModule, maxAnswer) != nil {
		return false
	}
	restoreModule := func() bool { return replace(modulePath, newModule, module, maxAnswer) == nil }
	copyPath, err := backup(dir, initFile)
	if err != nil {
		restoreModule()
		return false
	}
	if replace(initPath, initFile, newInit, initLimit) != nil {
		if restoreModule() && copyPath != "" {
			os.Remove(copyPath)
		}
		return false
	}
	rollback := func(giveUp bool) {
		// Remove only the inserted line, even if the person edited other lines.
		restored := true
		if newInit != initFile {
			now, err := readPlain(initPath, initLimit)
			if err != nil {
				restored = false
			} else {
				restored = removeManagedLine(initPath, now, !initFile.exists) == nil
			}
		}
		if restoreModule() && restored && copyPath != "" {
			os.Remove(copyPath)
		}
		c.run(ctx, "config", "reload")
		if giveUp {
			state.GaveUp = include(state.GaveUp, c.config)
			save()
		}
	}
	if _, ok := c.run(ctx, "config", "check", initPath); !ok {
		rollback(ctx.Err() == nil)
		return false
	}
	if _, ok := c.run(ctx, "config", "reload"); !ok {
		rollback(false)
		return false
	}
	verdict := c.wait(ctx, true)
	if ctx.Err() != nil {
		return false
	}
	if verdict != trusted {
		rollback(verdict != missing)
		return false
	}
	state.Added = include(state.Added, c.config)
	if !initFile.exists {
		state.Created = include(state.Created, c.config)
	}
	save()
	return newInit != initFile
}
