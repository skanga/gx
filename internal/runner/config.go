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
	"runtime"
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

func stringList(value any, label string) ([]string, error) {
	items, ok := value.([]any)
	if !ok {
		return nil, fmt.Errorf("%s: must be an array of strings", label)
	}
	var values []string
	for i, item := range items {
		text, ok := item.(string)
		if !ok {
			return nil, fmt.Errorf("%s[%d]: must be a string", label, i)
		}
		values = append(values, text)
	}
	return values, nil
}

func parseProvider(value any, home string) ([]string, error) {
	args, err := stringList(value, "provider")
	if err != nil {
		return nil, err
	}
	if len(args) == 0 {
		return nil, errors.New("provider: must name a program")
	}
	for i, arg := range args {
		if arg == "" {
			return nil, fmt.Errorf("provider[%d]: must not be empty", i)
		}
	}
	program := filepath.ToSlash(args[0])
	if strings.HasPrefix(program, "~/") {
		if home == "" {
			return nil, errors.New("provider[0]: ~/ needs a home folder")
		}
		program = strings.TrimRight(filepath.ToSlash(home), "/") + program[1:]
		args[0] = program
	}
	if strings.HasSuffix(program, "/") {
		return nil, errors.New("provider[0]: must name a program")
	}
	if !filepath.IsAbs(program) && (strings.Contains(program, "/") || filepath.VolumeName(program) != "") {
		return nil, errors.New("provider[0]: must be an absolute path or a bare program name")
	}
	return args, nil
}

func parseEnv(value any) ([]string, error) {
	names, err := stringList(value, "env")
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	for i, name := range names {
		if len(name) > 64 {
			return nil, fmt.Errorf("env[%d]: longer than 64 characters", i)
		}
		if !envName.MatchString(name) {
			return nil, fmt.Errorf("env[%d]: %q is not an environment variable name", i, name)
		}
		key := name
		if runtime.GOOS == "windows" {
			key = strings.ToUpper(key)
		}
		switch key {
		case "VERCEL_TOKEN", "VERCEL_AUTH_TOKEN", "VERCEL_OIDC_TOKEN":
			return nil, fmt.Errorf("env[%d]: %q is a Vercel token name, and env refuses it", i, name)
		}
		if seen[key] {
			return nil, fmt.Errorf("env[%d]: duplicate %q", i, name)
		}
		seen[key] = true
	}
	return names, nil
}

func folder(raw, home string) (string, error) {
	if strings.HasPrefix(raw, "~/") {
		if home == "" {
			return "", errors.New("~/ needs a home folder")
		}
		raw = filepath.ToSlash(home) + "/" + raw[2:]
	}
	if !filepath.IsAbs(raw) {
		return "", errors.New("folder must be absolute or start with ~/")
	}
	if slices.Contains(strings.Split(filepath.ToSlash(raw), "/"), "..") {
		return "", errors.New("folder must not contain .. segments")
	}
	return filepath.Clean(raw), nil
}

func validateTarget(target string, profiles map[string][]string) error {
	switch target {
	case "local", "remote", "isolated", "isolated:default":
		return nil
	}
	name, ok := strings.CutPrefix(target, "isolated:")
	if !ok {
		return fmt.Errorf("unknown runner %q", target)
	}
	if !profileName.MatchString(name) {
		return fmt.Errorf("profile name %q must be 1 to 40 characters of a-z, 0-9, _, or -", name)
	}
	if _, found := profiles[name]; !found {
		return fmt.Errorf("profile %q is not in profiles", name)
	}
	return nil
}

func requiredConfigString(entry map[string]any, label, key string) (string, error) {
	value, ok := entry[key]
	if !ok {
		return "", fmt.Errorf("%s.%s: required", label, key)
	}
	text, ok := value.(string)
	if !ok {
		return "", fmt.Errorf("%s.%s: must be a string", label, key)
	}
	return text, nil
}

func parseRule(raw any, index int, profiles map[string][]string) (Rule, error) {
	label := fmt.Sprintf("rules[%d]", index)
	entry, ok := raw.(map[string]any)
	if !ok {
		return Rule{}, fmt.Errorf("%s: must be an object", label)
	}
	for key := range entry {
		if key != "runner" && key != "command" {
			return Rule{}, fmt.Errorf("%s.%s: unknown key", label, key)
		}
	}
	command, err := requiredConfigString(entry, label, "command")
	if err != nil {
		return Rule{}, err
	}
	command = strings.Trim(command, " \t\n\r\v\f")
	if command == "" {
		return Rule{}, fmt.Errorf("%s.command: must not be empty", label)
	}
	target, err := requiredConfigString(entry, label, "runner")
	if err != nil {
		return Rule{}, err
	}
	if err = validateTarget(target, profiles); err != nil {
		return Rule{}, fmt.Errorf("%s.runner: %w", label, err)
	}
	return Rule{Command: command, Runner: target}, nil
}

func parseConfig(data []byte, home string) (Config, error) {
	cfg := Config{GraceMS: 5000}
	var obj map[string]any
	d := json.NewDecoder(bytes.NewReader(data))
	d.UseNumber()
	if !jsonwire.Valid(data) || !jsonwire.ValidWithinDepth(string(data), 8) {
		return Config{}, errors.New("config: not valid JSON")
	}
	if d.Decode(&obj) != nil || obj == nil {
		return Config{}, errors.New("config: must be a JSON object")
	}
	keys := []string{"profiles", "provider", "provider_args", "grace_ms", "rules", "workspaces", "env", "remote", "include", "bring_back", "vcpus"}
	for key := range obj {
		if !slices.Contains(keys, key) {
			return Config{}, fmt.Errorf("%s: unknown key", key)
		}
	}
	// Profiles must be known before validating targets. Use the reference
	// parser's field order so multiple mistakes produce a consistent first error.
	for _, key := range keys {
		v, exists := obj[key]
		if !exists {
			continue
		}
		var err error
		switch key {
		case "provider":
			cfg.Provider, err = parseProvider(v, home)
		case "provider_args":
			cfg.ProviderArgs, err = stringList(v, key)
		case "env":
			cfg.Env, err = parseEnv(v)
		case "grace_ms":
			n, _ := v.(json.Number)
			number, parseErr := n.Int64()
			if parseErr != nil {
				return Config{}, errors.New("grace_ms: must be an integer")
			}
			if number < 1000 || number > 60000 {
				return Config{}, errors.New("grace_ms: must be from 1000 to 60000")
			}
			cfg.GraceMS = int(number)
		case "vcpus":
			n, _ := v.(json.Number)
			number, parseErr := n.Int64()
			if parseErr != nil || !slices.Contains([]int64{1, 2, 4, 6, 8}, number) {
				return Config{}, errors.New("vcpus: must be 1, 2, 4, 6, or 8")
			}
			cfg.VCPUs = int(number)
		case "profiles":
			cfg.Profiles, err = parseLists(key, v, home)
		case "include":
			cfg.Include, err = parseLists(key, v, home)
		case "bring_back":
			cfg.BringBack, err = parseLists(key, v, home)
		case "remote":
			cfg.Remote, err = parseDestination(v)
		case "rules":
			items, ok := v.([]any)
			if !ok {
				return Config{}, errors.New("rules: must be an array")
			}
			for i, v := range items {
				rule, err := parseRule(v, i, cfg.Profiles)
				if err != nil {
					return Config{}, err
				}
				cfg.Rules = append(cfg.Rules, rule)
			}
		case "workspaces":
			items, ok := v.(map[string]any)
			if !ok {
				return Config{}, errors.New("workspaces: must be an object")
			}
			cfg.Workspaces = map[string]string{}
			for name, v := range items {
				path, err := folder(name, home)
				if err != nil {
					return Config{}, fmt.Errorf("workspaces[%q]: %w", name, err)
				}
				if _, exists := cfg.Workspaces[path]; exists {
					return Config{}, fmt.Errorf("workspaces[%q]: duplicate folder", name)
				}
				target, ok := v.(string)
				if !ok {
					return Config{}, fmt.Errorf("workspaces[%q]: must be a runner string", name)
				}
				if err := validateTarget(target, cfg.Profiles); err != nil {
					return Config{}, fmt.Errorf("workspaces[%q]: %w", name, err)
				}
				cfg.Workspaces[path] = target
			}
		}
		if err != nil {
			return Config{}, err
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
		return nil, fmt.Errorf("%s: must be an object", key)
	}
	out := map[string][]string{}
	for name, v := range items {
		label := fmt.Sprintf("%s[%q]", key, name)
		if key == "profiles" {
			if !profileName.MatchString(name) {
				return nil, fmt.Errorf("%s: name must be 1 to 40 characters of a-z, 0-9, _, or -", label)
			}
		} else {
			var err error
			name, err = folder(name, home)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", label, err)
			}
			if _, exists := out[name]; exists {
				return nil, fmt.Errorf("%s: duplicate folder", label)
			}
		}
		values, err := stringList(v, label)
		if err != nil {
			return nil, err
		}
		if key != "profiles" {
			if len(values) > 50 {
				return nil, fmt.Errorf("%s: must have at most 50 entries", label)
			}
			for i, path := range values {
				if err := validateRepoPath(path); err != nil {
					return nil, fmt.Errorf("%s[%d]: %w", label, i, err)
				}
			}
		}
		out[name] = values
	}
	return out, nil
}

func parseDestination(raw any) (*Destination, error) {
	fields, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New("remote: must be an object")
	}
	var dest Destination
	type destinationField struct {
		name string
		out  *string
	}
	keys := []destinationField{
		{"backend", &dest.Backend}, {"team_id", &dest.TeamID}, {"team_slug", &dest.TeamSlug},
		{"project_id", &dest.ProjectID}, {"project_name", &dest.ProjectName}, {"user_id", &dest.UserID}, {"confirmed_at", &dest.ConfirmedAt},
	}
	for key := range fields {
		if !slices.ContainsFunc(keys, func(field destinationField) bool { return field.name == key }) {
			return nil, fmt.Errorf("remote.%s: unknown key", key)
		}
	}
	for _, field := range keys {
		text, err := requiredConfigString(fields, "remote", field.name)
		if err != nil {
			return nil, err
		}
		if field.name == "backend" && text != "vercel" {
			return nil, errors.New(`remote.backend: must be "vercel"`)
		}
		*field.out = text
	}
	return &dest, nil
}
