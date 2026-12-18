package profile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"gx/internal/filelock"
	"gx/internal/safepath"
)

var modName = regexp.MustCompile("^[a-z0-9][a-z0-9-]{0,63}$")
var modToken = regexp.MustCompile("^[0-9a-f]{16}$")
var modVersion = regexp.MustCompile("^[A-Za-z0-9.+-]{1,64}$")

func ModsEnabled(storage string) bool { return ProfileExperimentEnabled(storage, "mods") }

// ProfileExperimentEnabled reads a profile-wide experiment such as mods or google.
func ProfileExperimentEnabled(storage, name string) bool {
	data, err := SettingsJSON(storage)
	if err != nil {
		return false
	}
	// Other settings can have any type.
	var root map[string]json.RawMessage
	if json.Unmarshal(data, &root) != nil {
		return false
	}
	var experiments map[string]json.RawMessage
	if json.Unmarshal(root["experimental"], &experiments) != nil {
		return false
	}
	return string(experiments[name]) == "true"
}

// The store counts disabled and broken entries toward the 32 distinct names.
func installedModNames(root string) ([]string, bool, error) {
	dir, err := os.Open(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	defer dir.Close()
	var names []string
	for {
		entries, err := dir.ReadDir(32)
		for _, entry := range entries {
			name := entry.Name()
			if strings.HasPrefix(name, ".") {
				continue
			}
			name = strings.TrimSuffix(name, ".off")
			if !slices.Contains(names, name) {
				if len(names) == 32 {
					slices.Sort(names)
					return names, true, nil
				}
				names = append(names, name)
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, false, err
		}
	}
	slices.Sort(names)
	return names, false, nil
}

func loadModAgent(storage, name string, fx bool) (AgentProfile, bool, error) {
	var empty AgentProfile
	if !ModsEnabled(storage) {
		return empty, false, nil
	}
	root, err := filepath.EvalSymlinks(filepath.Join(storage, "mods"))
	if err != nil {
		return empty, false, nil
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return empty, false, nil
	}
	var names []string
	var version string
	var held []*os.File
	defer func() {
		for _, f := range held {
			f.Close()
		}
	}()
	installed, _, err := installedModNames(root)
	if err != nil {
		return empty, false, err
	}
	for _, mod := range installed {
		dir, _, pin := pinEnabledMod(root, mod)
		if pin == nil {
			continue
		}
		agents, err := safepath.Open(filepath.Join(dir, "agents"), true)
		if err != nil {
			pin.Close()
			continue
		}
		agents.Close()
		if _, err := os.Stat(filepath.Join(dir, "agents", name, "profile.json")); errors.Is(err, os.ErrNotExist) {
			pin.Close()
			continue
		}
		held = append(held, pin)
		names = append(names, mod)
		version = dir
	}
	if len(names) == 0 {
		return empty, false, nil
	}
	if len(names) > 1 {
		return empty, false, fmt.Errorf("profile '%s' is defined by multiple mods (%s); remove or disable one", name, strings.Join(names, ", "))
	}
	p, err := readAgent(name, filepath.Join(version, "agents", name), version, fx)
	p.Source, p.ModName = "mod", names[0]
	return p, true, err
}

type ModSkillRoot struct {
	Name, Path string
}

// PinModSkillRoots keeps the installed versions available until release.
func PinModSkillRoots(storage string) (roots []ModSkillRoot, release func()) {
	release = pinModEntries(storage, func(mod PinnedMod) bool {
		path := filepath.Join(mod.Path, "skills")
		info, err := os.Lstat(path)
		if err != nil || !info.IsDir() {
			return false
		}
		roots = append(roots, ModSkillRoot{Name: mod.Name, Path: path})
		return true
	})
	return roots, release
}

type PinnedMod struct {
	Name, Path     string
	MCP, Providers json.RawMessage
}

func PinMCPMods(storage string) ([]PinnedMod, func()) {
	var mods []PinnedMod
	release := pinModEntries(storage, func(mod PinnedMod) bool {
		if len(modServers(mod.MCP)) == 0 {
			return false
		}
		mods = append(mods, mod)
		return true
	})
	return mods, release
}

func pinModEntries(storage string, keep func(PinnedMod) bool) func() {
	var pins []*os.File
	release := func() {
		for _, pin := range pins {
			pin.Close()
		}
		pins = nil
	}
	if !ModsEnabled(storage) {
		return release
	}
	root, err := filepath.EvalSymlinks(filepath.Join(storage, "mods"))
	if err != nil {
		return release
	}
	names, _, err := installedModNames(root)
	if err != nil {
		return release
	}
	for _, name := range names {
		dir, manifest, pin := pinEnabledMod(root, name)
		if pin == nil {
			continue
		}
		var fields struct{ MCP, Providers json.RawMessage }
		if json.Unmarshal(manifest, &fields) == nil && keep(PinnedMod{Name: name, Path: dir, MCP: fields.MCP, Providers: fields.Providers}) {
			pins = append(pins, pin)
		} else {
			pin.Close()
		}
	}
	return release
}

// Re-resolve the live link if an update retired its version before we pinned it.
func pinEnabledMod(root, mod string) (string, []byte, *os.File) {
	if !modName.MatchString(mod) {
		return "", nil, nil
	}
	live := filepath.Join(root, mod)
	for attempt := 0; attempt < 8; attempt++ {
		if _, err := os.Lstat(live + ".off"); !errors.Is(err, os.ErrNotExist) {
			return "", nil, nil
		}
		target, err := os.Readlink(live)
		prefix := ".store/" + mod + "-"
		token, ok := strings.CutPrefix(filepath.ToSlash(target), prefix)
		if err != nil || !ok || !modToken.MatchString(token) {
			return "", nil, nil
		}
		dir := filepath.Join(root, target)
		pin, err := pinMod(root, filepath.Base(dir))
		if err != nil {
			return "", nil, nil
		}
		current, err := os.Readlink(live)
		if err != nil || current != target {
			pin.Close()
			continue
		}
		manifest, err := readModManifest(dir)
		if err != nil || !validModManifest(mod, manifest) {
			pin.Close()
			return "", nil, nil
		}
		return dir, manifest, pin
	}
	return "", nil, nil
}

// Mod cleanup takes the exclusive lock on this same version file.
func pinMod(root, folder string) (*os.File, error) {
	dir := root
	for _, part := range []string{".locks", "pins"} {
		dir = filepath.Join(dir, part)
		if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		f, err := safepath.Open(dir, true)
		if err != nil {
			return nil, err
		}
		f.Close()
	}
	path := filepath.Join(dir, folder)
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if errors.Is(err, os.ErrExist) {
		f, err = safepath.Open(path, false)
	}
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(2 * time.Second)
	for {
		err = filelock.TryShared(f)
		if err == nil {
			return f, nil
		}
		if !errors.Is(err, filelock.ErrBusy) || time.Now().After(deadline) {
			f.Close()
			return nil, err
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func readModManifest(dir string) ([]byte, error) {
	f, err := safepath.Open(filepath.Join(dir, "mod.json"), false)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return io.ReadAll(io.LimitReader(f, (64<<10)+1))
}

func validModManifest(name string, data []byte) bool {
	if len(data) > 64<<10 || !utf8.Valid(data) || !json.Valid(data) {
		return false
	}
	// encoding/json keeps the last duplicate. The mod format rejects duplicates.
	decoder := json.NewDecoder(bytes.NewReader(data))
	if tok, _ := decoder.Token(); tok != json.Delim('{') {
		return false
	}
	seen := make(map[string]bool)
	for decoder.More() {
		token, err := decoder.Token()
		if err != nil {
			return false
		}
		k, ok := token.(string)
		if !ok {
			return false
		}
		if seen[k] {
			return false
		}
		seen[k] = true
		var v json.RawMessage
		if decoder.Decode(&v) != nil {
			return false
		}
		switch k {
		case "name", "description", "version":
			var s string
			if string(v) == "null" || json.Unmarshal(v, &s) != nil {
				return false
			}
			switch k {
			case "name":
				if s != name {
					return false
				}
			case "version":
				if !modVersion.MatchString(s) {
					return false
				}
			case "description":
				if len(s) > 512 || strings.IndexFunc(s, func(r rune) bool {
					return unicode.IsControl(r) || r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069
				}) >= 0 {
					return false
				}
			}
		case "providers", "mcp":
			var members map[string]json.RawMessage
			if json.Unmarshal(v, &members) != nil || members == nil || len(members) > 32 {
				return false
			}
		default:
			return false
		}
	}
	return seen["name"] && seen["version"]
}

// SetModEnabled moves an installed entry between its enabled and disabled names.
func SetModEnabled(storage, name string, enabled bool) error {
	return changeModLink(storage, name, func(path string, on bool, _ os.FileInfo) error {
		if enabled == on {
			return nil
		}
		target := path + ".off"
		if enabled {
			target = strings.TrimSuffix(path, ".off")
		}
		return os.Rename(path, target)
	})
}

// RemoveMod unlinks the entry itself, including a dangling link.
func RemoveMod(storage, name string) error {
	return changeModLink(storage, name, func(path string, _ bool, entry os.FileInfo) error {
		if entry.IsDir() {
			return errors.New("mod entry is a directory")
		}
		return os.Remove(path)
	})
}

func changeModLink(storage, name string, change func(string, bool, os.FileInfo) error) error {
	if !ModsEnabled(storage) {
		return errors.New("enable experimental.mods in settings.json to manage mods")
	}
	if !modName.MatchString(name) {
		return errors.New("mod name must use lowercase letters, digits, and hyphens only")
	}
	missing := fmt.Errorf("mod '%s' is not installed", name)
	root, err := filepath.Abs(filepath.Join(storage, "mods"))
	if err != nil {
		return err
	}
	root, err = filepath.EvalSymlinks(root)
	if errors.Is(err, os.ErrNotExist) {
		return missing
	}
	if err != nil {
		return err
	}
	locks := filepath.Join(root, ".locks")
	if err = os.Mkdir(locks, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	dir, err := safepath.Open(locks, true)
	if err != nil {
		return err
	}
	dir.Close()
	lock, err := filelock.Try(filepath.Join(locks, name))
	if err != nil {
		return err
	}
	// Release the name lock before attempting any other mod's collection lock.
	err = func() error {
		defer lock.Close()
		path := filepath.Join(root, name)
		on, onErr := os.Lstat(path)
		off, offErr := os.Lstat(path + ".off")
		if onErr != nil && !errors.Is(onErr, os.ErrNotExist) {
			return onErr
		}
		if offErr != nil && !errors.Is(offErr, os.ErrNotExist) {
			return offErr
		}
		switch {
		case on != nil && off != nil:
			return errors.New("mod has both enabled and disabled links")
		case on != nil:
			return change(path, true, on)
		case off != nil:
			return change(path+".off", false, off)
		default:
			return missing
		}
	}()
	if err == nil {
		collectModStore(root, name)
	}
	return err
}

// ModProfileClashes follows agent lookup precedence. Check for profile.json
// without opening it, so even a broken profile or FIFO can be diagnosed.
func ModProfileClashes(storage string) []string {
	owners := make(map[string][]string)
	release := pinModEntries(storage, func(mod PinnedMod) bool {
		root := filepath.Join(mod.Path, "agents")
		dir, err := safepath.Open(root, true)
		if err != nil {
			return false
		}
		defer dir.Close()
		for {
			entries, readErr := dir.ReadDir(64)
			for _, entry := range entries {
				name := entry.Name()
				if !entry.IsDir() || name == "main" || !ValidAgentProfileName(name) {
					continue
				}
				if _, err := os.Stat(filepath.Join(root, name, "profile.json")); errors.Is(err, os.ErrNotExist) {
					continue
				}
				if _, err := os.Stat(filepath.Join(storage, "agents", name, "profile.json")); !errors.Is(err, os.ErrNotExist) {
					continue
				}
				owners[name] = append(owners[name], mod.Name)
			}
			if readErr != nil {
				break
			}
		}
		return false
	})
	release()
	var clashes []string
	for name, mods := range owners {
		if len(mods) > 1 {
			clashes = append(clashes, fmt.Sprintf("profile '%s' is defined by multiple mods (%s), so neither loads", name, strings.Join(mods, ", ")))
		}
	}
	slices.Sort(clashes)
	return clashes
}
