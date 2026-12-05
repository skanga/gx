package profile

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	"gx/internal/filelock"
	"gx/internal/safepath"
)

type ModChanges struct{ Command, MCP, Files, Sends bool }
type ModRefresh struct {
	Pinned, Previous, Commit string
	Current                  bool
}

var errModCurrent = errors.New("mod is already up to date")

type installedVersion struct {
	name, target, dir string
	record            ModSource
	manifest          localModManifest
}

// Accept a concurrent enable or disable, but never replace a different version.
func (v installedVersion) currentLink(root string) (string, error) {
	var found string
	for _, suffix := range []string{"", ".off"} {
		link := filepath.Join(root, v.name+suffix)
		target, err := os.Readlink(link)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || target != v.target || found != "" {
			return "", errors.New("installed mod changed during update")
		}
		found = link
	}
	if found == "" {
		return "", fmt.Errorf("mod '%s' is not installed", v.name)
	}
	return found, nil
}

func UpdateMod(ctx context.Context, storage, name string, confirm func(ModShow, ModChanges) error) (ModRefresh, error) {
	var result ModRefresh
	if !ModsEnabled(storage) {
		return result, errors.New("enable experimental.mods in settings.json to manage mods")
	}
	if !modName.MatchString(name) {
		return result, fmt.Errorf("invalid mod name '%s'", name)
	}
	root, err := filepath.Abs(filepath.Join(storage, "mods"))
	if err != nil {
		return result, err
	}
	root, err = filepath.EvalSymlinks(root)
	if errors.Is(err, os.ErrNotExist) {
		return result, fmt.Errorf("mod '%s' is not installed", name)
	}
	if err != nil {
		return result, err
	}
	live := filepath.Join(root, name)
	target, err := os.Readlink(live)
	if errors.Is(err, os.ErrNotExist) {
		target, err = os.Readlink(live + ".off")
	}
	if errors.Is(err, os.ErrNotExist) {
		return result, fmt.Errorf("mod '%s' is not installed", name)
	}
	token, ok := strings.CutPrefix(filepath.ToSlash(target), ".store/"+name+"-")
	if err != nil || !ok || !modToken.MatchString(token) {
		return result, fmt.Errorf("mod '%s' is broken", name)
	}
	old := installedVersion{name: name, target: target, dir: filepath.Join(root, target)}
	pin, err := pinMod(root, filepath.Base(old.dir))
	if err != nil {
		return result, err
	}
	defer func() {
		if pin != nil {
			pin.Close()
		}
	}()
	if _, err = old.currentLink(root); err != nil {
		return result, err
	}
	old.manifest, err = installManifest(old.dir)
	if err != nil || old.manifest.Name != name {
		return result, fmt.Errorf("mod '%s' is broken", name)
	}
	old.record = readModSource(old.dir)
	if old.record.Source == nil {
		if _, err = os.Lstat(filepath.Join(old.dir, ".fx-mod-source.json")); errors.Is(err, os.ErrNotExist) {
			return result, fmt.Errorf("mod '%s' has no saved source record", name)
		}
		return result, fmt.Errorf("mod '%s' has an unreadable source record", name)
	}
	if old.record.Pinned {
		result.Pinned = *old.record.Ref
		return result, nil
	}
	if old.record.Commit != nil {
		result.Previous = *old.record.Commit
	}
	preview, err := publishMod(ctx, storage, *old.record.Source, &old, confirm)
	if errors.Is(err, errModCurrent) {
		result.Current = true
		return result, nil
	}
	if err != nil {
		return result, err
	}
	if preview.Commit != nil {
		result.Commit = *preview.Commit
	}
	pin.Close()
	pin = nil
	collectModStore(root, name)
	return result, nil
}

// A later store change retries collection for a removed mod whose version
// was still pinned when its live link disappeared.
func collectModStore(root, name string) {
	collectRetiredModVersions(root, name)
	store, err := safepath.Open(filepath.Join(root, ".store"), true)
	if err != nil {
		return
	}
	defer store.Close()
	seen := map[string]bool{name: true}
	for {
		entries, readErr := store.ReadDir(64)
		for _, entry := range entries {
			folder := entry.Name()
			cut := strings.LastIndexByte(folder, '-')
			if cut < 1 || !modToken.MatchString(folder[cut+1:]) {
				continue
			}
			mod := folder[:cut]
			if seen[mod] || !modName.MatchString(mod) {
				continue
			}
			seen[mod] = true
			_, on := os.Lstat(filepath.Join(root, mod))
			_, off := os.Lstat(filepath.Join(root, mod+".off"))
			if errors.Is(on, os.ErrNotExist) && errors.Is(off, os.ErrNotExist) {
				collectRetiredModVersions(root, mod)
			}
		}
		if readErr != nil {
			return
		}
	}
}

// Retired copies remain available to pinned readers. Retry them on later updates.
func collectRetiredModVersions(root, name string) {
	lock, err := filelock.Try(filepath.Join(root, ".locks", name))
	if err != nil {
		return
	}
	defer lock.Close()
	var live []string
	for _, suffix := range []string{"", ".off"} {
		target, err := os.Readlink(filepath.Join(root, name+suffix))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return
		}
		live = append(live, filepath.Base(target))
	}
	store := filepath.Join(root, ".store")
	dir, err := safepath.Open(store, true)
	if err != nil {
		return
	}
	defer dir.Close()
	pins := filepath.Join(root, ".locks", "pins")
	if err = os.Mkdir(pins, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return
	}
	pd, err := safepath.Open(pins, true)
	if err != nil {
		return
	}
	defer pd.Close()
	for {
		entries, err := dir.ReadDir(64)
		for _, e := range entries {
			token, ok := strings.CutPrefix(e.Name(), name+"-")
			if !ok || !modToken.MatchString(token) || !e.IsDir() || slices.Contains(live, e.Name()) {
				continue
			}
			pin, err := filelock.Try(filepath.Join(pins, e.Name()))
			if err == nil {
				removed := os.RemoveAll(filepath.Join(store, e.Name())) == nil
				pin.Close()
				if removed {
					os.Remove(filepath.Join(pins, e.Name()))
				}
			}
		}
		if err != nil {
			return
		}
	}
}

func (v installedVersion) changes(stage string, m localModManifest, preview ModShow, live string) ModChanges {
	var diff ModChanges
	old, _ := modProviders(v.manifest.Providers, live)
	programs := false
	for _, p := range preview.Providers {
		var prev ModProvider
		for _, o := range old {
			if o.Name == p.Name {
				prev = o
				break
			}
		}
		if p.BaseURL != prev.BaseURL {
			diff.Sends = true
		}
		for _, send := range p.Sends {
			if !slices.Contains(prev.Sends, send) {
				diff.Sends = true
			}
		}
		if len(p.Command) > 0 {
			programs = true
			if !slices.Equal(p.Command, prev.Command) {
				diff.Command = true
			}
		}
	}
	before, after := serverChanges(v.manifest.MCP), serverChanges(m.MCP)
	for _, s := range preview.MCP {
		programs = programs || s.Transport == "stdio"
		if !reflect.DeepEqual(before[s.Name], after[s.Name]) {
			diff.MCP = true
		}
	}
	if programs {
		a, e1 := modDigest(v.dir)
		b, e2 := modDigest(stage)
		diff.Files = e1 != nil || e2 != nil || a != b
	}
	return diff
}

// The preview omits header and environment values. Compare those too without
// putting their contents into confirmation messages.
type modServerSettings struct {
	View                    ModServer
	Env, Headers, HeaderEnv [][2]string
	Bearer                  string
	OAuth                   map[string]any
}

func serverChanges(raw json.RawMessage) map[string]modServerSettings {
	var fields map[string]struct {
		Env, Environment, Headers json.RawMessage
		HeaderEnv                 json.RawMessage `json:"header_env"`
		Bearer                    string          `json:"bearer_token_env"`
		OAuth                     map[string]any
	}
	json.Unmarshal(raw, &fields)
	result := map[string]modServerSettings{}
	for _, s := range modServers(raw) {
		f := fields[s.Name]
		if f.Environment != nil {
			f.Env = f.Environment
		}
		state := modServerSettings{View: s}
		state.Env = stringMembers(f.Env)
		if s.Transport != "stdio" {
			state.Headers = stringMembers(f.Headers)
			state.HeaderEnv = stringMembers(f.HeaderEnv)
			state.Bearer = f.Bearer
			state.OAuth = f.OAuth
		}
		result[s.Name] = state
	}
	return result
}

func stringMembers(raw json.RawMessage) [][2]string {
	members, _ := modMembers(raw)
	var result [][2]string
	for _, m := range members {
		var value string
		json.Unmarshal(m.raw, &value)
		result = append(result, [2]string{m.name, value})
	}
	return result
}

func modDigest(dir string) ([32]byte, error) {
	hash := sha256.New()
	var total int64
	count := 0
	err := filepath.WalkDir(dir, func(path string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		if rel == ".fx-mod-source.json" || rel == ".git" {
			if e.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if e.IsDir() {
			return nil
		}
		count++
		if !e.Type().IsRegular() || count > 4096 {
			return errModTooLarge
		}
		f, err := safepath.Open(path, false)
		if err != nil {
			return err
		}
		defer f.Close()
		st, err := f.Stat()
		if err != nil {
			return err
		}
		hash.Write([]byte(filepath.ToSlash(rel)))
		hash.Write([]byte{0})
		var header [9]byte
		if st.Mode().Perm()&0111 != 0 {
			header[0] = 1
		}
		binary.LittleEndian.PutUint64(header[1:], uint64(st.Size()))
		hash.Write(header[:])
		n, err := io.Copy(hash, io.LimitReader(f, modCopyLimit-total+1))
		total += n
		if total > modCopyLimit || n != st.Size() {
			return errModTooLarge
		}
		return err
	})
	var sum [32]byte
	copy(sum[:], hash.Sum(nil))
	return sum, err
}
