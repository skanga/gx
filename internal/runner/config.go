// Package runner reads the profile's command placement configuration.
package runner

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync/atomic"

	"gx/internal/jsonwire"
	"gx/internal/safepath"
)

type Rule struct {
	Command string
	Runner  string
}

type Destination struct {
	Backend     string `json:"backend"`
	TeamID      string `json:"team_id"`
	TeamSlug    string `json:"team_slug"`
	ProjectID   string `json:"project_id"`
	ProjectName string `json:"project_name"`
	UserID      string `json:"user_id"`
	ConfirmedAt string `json:"confirmed_at"`
}

type Config struct {
	fingerprint                  [32]byte
	current                      *atomic.Pointer[Destination]
	Provider, ProviderArgs, Env  []string
	GraceMS, VCPUs               int
	Rules                        []Rule
	Workspaces                   map[string]string
	Profiles, Include, BringBack map[string][]string
	Remote                       *Destination
}

const maxConfigBytes = 256 << 10

func ReadConfig(root string) (Config, error) {
	root, err := filepath.EvalSymlinks(root)
	if err != nil {
		return Config{}, err
	}
	path, err := filepath.Abs(filepath.Join(root, "sandbox", "config.json"))
	if err != nil {
		return Config{}, err
	}
	f, err := safepath.Open(path, false)
	if err != nil {
		return Config{current: new(atomic.Pointer[Destination])}, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, maxConfigBytes+1))
	if err != nil {
		return Config{}, err
	}
	if len(data) > maxConfigBytes {
		return Config{}, errors.New("sandbox config exceeds 256 KiB")
	}
	home, _ := os.UserHomeDir()
	return parseConfig(data, home)
}

var profileName = regexp.MustCompile(`^[a-z0-9_-]{1,40}$`)
var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,63}$`)

// decode checks the exact JSON shape, including null values that encoding/json
// would otherwise silently convert to empty strings, slices or maps.
func decode(value any, dst any) error {
	switch p := dst.(type) {
	case *string:
		s, ok := value.(string)
		if !ok {
			return errors.New("expected string")
		}
		*p = s
	case *[]string:
		items, ok := value.([]any)
		if !ok {
			return errors.New("expected array of strings")
		}
		for _, item := range items {
			s, ok := item.(string)
			if !ok {
				return errors.New("expected string")
			}
			*p = append(*p, s)
		}
	case *int:
		n, ok := value.(json.Number)
		if !ok {
			return errors.New("expected integer")
		}
		v, err := n.Int64()
		if err != nil || v < 0 || v > 60000 {
			return errors.New("invalid integer")
		}
		*p = int(v)
	default:
		return errors.New("unsupported sandbox setting type")
	}
	return nil
}

func folder(raw, home string) (string, error) {
	if strings.HasPrefix(raw, "~/") && home != "" {
		raw = filepath.ToSlash(home) + "/" + raw[2:]
	}
	if !filepath.IsAbs(filepath.FromSlash(raw)) || slices.Contains(strings.Split(raw, "/"), "..") {
		return "", errors.New("expected absolute folder without ..")
	}
	return filepath.Clean(filepath.FromSlash(raw)), nil
}

func validTarget(target string, profiles map[string][]string) bool {
	if slices.Contains([]string{"local", "remote", "isolated", "isolated:default"}, target) {
		return true
	}
	name, ok := strings.CutPrefix(target, "isolated:")
	_, found := profiles[name]
	return ok && found
}

func parseConfig(data []byte, home string) (Config, error) {
	cfg := Config{GraceMS: 5000}
	var obj map[string]any
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if !jsonwire.Valid(data) || !jsonwire.ValidWithinDepth(string(data), 8) || d.Decode(&obj) != nil || obj == nil {
		return Config{}, errors.New("sandbox config must be a JSON object")
	}
	for key, v := range obj {
		var err error
		switch key {
		case "provider":
			err = decode(v, &cfg.Provider)
			if err == nil && (len(cfg.Provider) == 0 || slices.Contains(cfg.Provider, "")) {
				err = errors.New("expected nonempty program and arguments")
			}
			if err == nil {
				p := cfg.Provider[0]
				if strings.HasPrefix(p, "~/") && home != "" {
					p = filepath.ToSlash(home) + "/" + p[2:]
				}
				if strings.HasSuffix(p, "/") || strings.Contains(p, "/") && !filepath.IsAbs(p) {
					err = errors.New("expected an absolute path or bare program name")
				}
				cfg.Provider[0] = p
			}
		case "provider_args":
			err = decode(v, &cfg.ProviderArgs)
		case "env":
			err = decode(v, &cfg.Env)
			seen := map[string]bool{}
			for _, name := range cfg.Env {
				if !envName.MatchString(name) || slices.Contains([]string{"VERCEL_TOKEN", "VERCEL_AUTH_TOKEN", "VERCEL_OIDC_TOKEN"}, name) || seen[name] {
					err = errors.New("invalid, reserved or duplicate environment name")
					break
				}
				seen[name] = true
			}
		case "grace_ms":
			err = decode(v, &cfg.GraceMS)
			if err == nil && cfg.GraceMS < 1000 {
				err = errors.New("expected 1000 to 60000")
			}
		case "vcpus":
			err = decode(v, &cfg.VCPUs)
			if err == nil && !slices.Contains([]int{1, 2, 4, 6, 8}, cfg.VCPUs) {
				err = errors.New("expected 1, 2, 4, 6 or 8")
			}
		case "profiles", "bring_back", "include":
			var entries map[string][]string
			entries, err = parseLists(key, v, home)
			switch key {
			case "profiles":
				cfg.Profiles = entries
			case "include":
				cfg.Include = entries
			case "bring_back":
				cfg.BringBack = entries
			}
		case "remote":
			cfg.Remote, err = parseDestination(v)
		case "rules", "workspaces": // Targets are validated after all profiles have been read.
		default:
			err = errors.New("unknown key")
		}
		if err != nil {
			return Config{}, fmt.Errorf("%s: %w", key, err)
		}
	}
	if raw, exists := obj["rules"]; exists {
		items, ok := raw.([]any)
		if !ok {
			return Config{}, errors.New("rules: expected array")
		}
		for i, v := range items {
			entry, ok := v.(map[string]any)
			command, _ := entry["command"].(string)
			target, _ := entry["runner"].(string)
			command = strings.Trim(command, " \t\n\r\v\f")
			if !ok || len(entry) != 2 || command == "" || !validTarget(target, cfg.Profiles) {
				return Config{}, fmt.Errorf("invalid rules[%d]", i)
			}
			cfg.Rules = append(cfg.Rules, Rule{command, target})
		}
	}
	if raw, exists := obj["workspaces"]; exists {
		items, ok := raw.(map[string]any)
		if !ok {
			return Config{}, errors.New("workspaces: expected object")
		}
		cfg.Workspaces = map[string]string{}
		for name, v := range items {
			path, err := folder(name, home)
			target, _ := v.(string)
			if err != nil || cfg.Workspaces[path] != "" || !validTarget(target, cfg.Profiles) {
				return Config{}, fmt.Errorf("invalid workspace %q", name)
			}
			cfg.Workspaces[path] = target
		}
	}
	delete(obj, "remote")
	canonical, err := json.Marshal(obj)
	if err != nil {
		return Config{}, err
	}
	cfg.fingerprint = sha256.Sum256(canonical)
	cfg.current = new(atomic.Pointer[Destination])
	cfg.current.Store(cfg.Remote)
	return cfg, nil
}

func parseLists(key string, raw any, home string) (map[string][]string, error) {
	items, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New("expected object")
	}
	out := map[string][]string{}
	for name, v := range items {
		var values []string
		if err := decode(v, &values); err != nil {
			return nil, err
		}
		if key == "profiles" {
			if !profileName.MatchString(name) {
				return nil, errors.New("invalid profile name")
			}
		} else {
			var err error
			name, err = folder(name, home)
			if err != nil {
				return nil, err
			}
			if _, exists := out[name]; exists {
				return nil, errors.New("duplicate folder")
			}
			if len(values) > 50 {
				return nil, errors.New("too many paths")
			}
			for _, path := range values {
				if len(path) > 1024 {
					return nil, errors.New("path exceeds 1024 bytes")
				}
				for _, part := range strings.Split(path, "/") {
					if part == "" || part == "." || part == ".." || strings.EqualFold(part, ".git") {
						return nil, errors.New("invalid repository path")
					}
				}
			}
		}
		out[name] = values
	}
	return out, nil
}

func parseDestination(raw any) (*Destination, error) {
	fields, ok := raw.(map[string]any)
	var dest Destination
	if !ok || len(fields) != 7 {
		return nil, errors.New("expected seven destination fields")
	}
	for k, p := range map[string]*string{"backend": &dest.Backend, "team_id": &dest.TeamID, "team_slug": &dest.TeamSlug, "project_id": &dest.ProjectID, "project_name": &dest.ProjectName, "user_id": &dest.UserID, "confirmed_at": &dest.ConfirmedAt} {
		if err := decode(fields[k], p); err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}
	}
	if dest.Backend != "vercel" {
		return nil, errors.New("unknown remote backend")
	}
	return &dest, nil
}
