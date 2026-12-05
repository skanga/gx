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

func modsEnabled(storage string) bool {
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
	return string(experiments["mods"]) == "true"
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

func loadModAgent(storage, name string) (AgentProfile, bool, error) {
	var empty AgentProfile
	if !modsEnabled(storage) {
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
		dir, pin := findModAgent(root, mod, name)
		if pin == nil {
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
	p, err := readAgent(name, filepath.Join(version, "agents", name), version)
	return p, true, err
}

// Re-resolve the live link if an update retired its version before we pinned it.
func findModAgent(root, mod, name string) (string, *os.File) {
	if !modName.MatchString(mod) {
		return "", nil
	}
	live := filepath.Join(root, mod)
	for attempt := 0; attempt < 8; attempt++ {
		if _, err := os.Lstat(live + ".off"); !errors.Is(err, os.ErrNotExist) {
			return "", nil
		}
		target, err := os.Readlink(live)
		prefix := ".store/" + mod + "-"
		token, ok := strings.CutPrefix(filepath.ToSlash(target), prefix)
		if err != nil || !ok || !modToken.MatchString(token) {
			return "", nil
		}
		dir := filepath.Join(root, target)
		pin, err := pinMod(root, filepath.Base(dir))
		if err != nil {
			return "", nil
		}
		current, err := os.Readlink(live)
		if err != nil || current != target {
			pin.Close()
			continue
		}
		agents, err := safepath.Open(filepath.Join(dir, "agents"), true)
		if err != nil {
			pin.Close()
			return "", nil
		}
		agents.Close()
		manifest, err := readModManifest(dir)
		if err != nil || !validModManifest(mod, manifest) {
			pin.Close()
			return "", nil
		}
		if _, err := os.Stat(filepath.Join(dir, "agents", name, "profile.json")); errors.Is(err, os.ErrNotExist) {
			pin.Close()
			return "", nil
		}
		return dir, pin
	}
	return "", nil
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

// SetModEnabled moves the installed entry under the same per-name lock used by fx.
func SetModEnabled(storage, name string, enabled bool) error {
	if !modsEnabled(storage) {
		return errors.New("enable experimental.mods in settings.json to manage mods")
	}
	if !modName.MatchString(name) {
		return errors.New("mod name must use lowercase letters, digits, and hyphens only")
	}
	root := filepath.Join(storage, "mods")
	missing := fmt.Errorf("mod '%s' is not installed", name)
	if _, err := os.Stat(root); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return missing
		}
		return err
	}
	locks := filepath.Join(root, ".locks")
	if err := os.Mkdir(locks, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	lock, err := filelock.Try(filepath.Join(locks, name))
	if err != nil {
		return err
	}
	defer lock.Close()
	on := filepath.Join(root, name)
	from, to := on, on+".off"
	if enabled {
		from, to = to, from
	}
	_, fromErr := os.Lstat(from)
	_, toErr := os.Lstat(to)
	for _, err := range []error{fromErr, toErr} {
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	switch {
	case fromErr == nil && toErr == nil:
		return errors.New("mod has both enabled and disabled links")
	case toErr == nil:
		return nil
	case fromErr != nil:
		return missing
	default:
		return os.Rename(from, to)
	}
}
