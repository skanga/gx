package profile

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"gx/internal/jsonwire"
	"gx/internal/model"
	"gx/internal/safepath"
)

type NameList []string

func (l NameList) Allows(name string) bool {
	return l == nil || !slices.Contains(l, "!"+name) && (slices.Contains(l, "*") || slices.Contains(l, name))
}

type AgentProfile struct {
	// Launch diagnostics are excluded from saved sessions.
	Source, ModName string            `json:"-"`
	IgnoredKeys     []string          `json:"-"`
	FX              *FXProfileBinding `json:",omitempty"`
	FXModeOverride  string            `json:",omitempty"`

	Speed                             string `json:",omitempty"` // The speed selected for this child.
	Provider                          string `json:",omitempty"` // The provider selected when a child was created.
	Name, Model, Mode, Effort, Prompt string
	Replace                           bool
	Tools, Servers                    NameList
}

var agentName = regexp.MustCompile("^[a-z0-9_-]{1,64}$")

func ValidAgentProfileName(name string) bool { return agentName.MatchString(name) }

func LoadAgent(storage, repo, name string) (AgentProfile, error) {
	return loadAgent(storage, repo, name, ".gx")
}

func loadAgent(storage, repo, name, projectDir string) (AgentProfile, error) {
	p := AgentProfile{Name: name}
	if !ValidAgentProfileName(name) {
		return p, fmt.Errorf("invalid agent profile name %q", name)
	}
	if name == "main" {
		return p, nil
	}
	home := filepath.Join(storage, "agents", name)
	if found, err := readAgent(name, home, "", projectDir == ".fx"); !errors.Is(err, os.ErrNotExist) {
		return found, err
	}
	if mod, ok, err := loadModAgent(storage, name, projectDir == ".fx"); ok || err != nil {
		return mod, err
	}
	project := filepath.Join(repo, projectDir, "agents", name)
	if found, err := readAgent(name, project, repo, projectDir == ".fx"); !errors.Is(err, os.ErrNotExist) {
		return found, err
	}
	if name == "agent" {
		return p, nil
	}
	profiles, limited := AgentCompletions(storage, repo)
	var names []string
	for _, candidate := range profiles {
		names = append(names, candidate.Name)
	}
	if limited {
		names = append(names, "…")
	}
	return p, fmt.Errorf("no profile named '%s'. Profiles: %s", name, strings.Join(names, ", "))
}

func readAgent(name, dir, within string, fx bool) (AgentProfile, error) {
	p := AgentProfile{Name: name}
	data, err := agentFile(filepath.Join(dir, "profile.json"), within, 64<<10)
	if err != nil {
		return p, err
	}
	p, err = parseAgentSettings(name, data, within != "", fx)
	p.Source = "home"
	if within != "" {
		p.Source = "project"
	}
	if err != nil {
		return p, err
	}
	prompt, err := agentFile(filepath.Join(dir, "prompt.md"), within, 256<<10)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return p, err
	}
	p.Prompt = string(prompt)
	if !fx {
		p.Prompt = strings.TrimSpace(p.Prompt)
	}
	return p, nil
}

func parseAgentSettings(name string, data []byte, project, fx bool) (AgentProfile, error) {
	p := AgentProfile{Name: name}
	depth := 10000 // encoding/json nesting limit
	if fx {
		depth = 128
	}
	if !utf8.Valid(data) || !jsonwire.ValidWithinDepth(string(data), depth) {
		return p, fmt.Errorf("profile '%s': profile.json is not valid JSON", name)
	}
	if !strings.HasPrefix(strings.TrimSpace(string(data)), "{") {
		return p, fmt.Errorf("profile '%s': profile.json must be a JSON object", name)
	}
	var description, promptMode string
	for k, raw := range jsonwire.ObjectFields(data) {
		var dst *string
		switch k {
		case "description":
			dst = &description
		case "model":
			dst = &p.Model
		case "permission_mode":
			if project {
				p.IgnoredKeys = append(p.IgnoredKeys, k)
				continue
			}
			dst = &p.Mode
		case "effort":
			dst = &p.Effort
		case "prompt":
			dst = &promptMode
		case "tools", "mcp_servers":
			var list NameList
			if json.Unmarshal(raw, &list) != nil || list == nil {
				return p, fmt.Errorf("profile '%s': %s must be a list of names", name, k)
			}
			for i, v := range list {
				if v == "" || len(v) > 256 {
					return p, fmt.Errorf("profile '%s': %s must be a list of names", name, k)
				}
				if k == "tools" {
					list[i] = canonicalToolRule(v)
				}
			}
			if k == "tools" {
				p.Tools = list
			} else {
				p.Servers = list
			}
			continue
		default:
			p.IgnoredKeys = append(p.IgnoredKeys, k)
			continue
		}
		if json.Unmarshal(raw, dst) != nil || *dst == "" {
			return p, fmt.Errorf("profile '%s': %s must be a non-empty string", name, k)
		}
		switch k {
		case "model":
			if !model.ValidModelID(p.Model) {
				return p, fmt.Errorf("profile '%s': model must be 1 to 1024 bytes of valid text with no control character and no space at either end", name)
			}
		case "permission_mode":
			mode := CanonicalPermissionMode(p.Mode)
			if mode == "" {
				return p, fmt.Errorf("profile '%s': unknown permission_mode '%s'", name, escapedSetting(p.Mode))
			}
			p.Mode = mode
		case "effort":
			level, err := model.ParseEffort(p.Effort)
			if err != nil {
				return p, fmt.Errorf("profile '%s': unknown effort '%s'", name, escapedSetting(p.Effort))
			}
			p.Effort = level
		case "prompt":
			if promptMode != "append" && promptMode != "replace" {
				return p, fmt.Errorf("profile '%s': prompt must be 'append' or 'replace'", name)
			}
		}
	}
	if description == "" {
		return p, fmt.Errorf("profile '%s' needs a description", name)
	}
	p.Replace = promptMode == "replace"
	return p, nil
}

func agentFile(path, within string, limit int64) ([]byte, error) {
	real, err := agentPath(path, within)
	if err != nil {
		return nil, err
	}
	f, err := safepath.Open(real, false)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s exceeds %d bytes", path, limit)
	}
	return data, err
}

func agentPath(path, within string) (string, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	if within != "" {
		root, err := filepath.EvalSymlinks(within)
		if err != nil {
			return "", err
		}
		rel, err := filepath.Rel(root, real)
		if err != nil || !filepath.IsLocal(rel) {
			return "", fmt.Errorf("profile file %s links outside the repository", path)
		}
	}
	return filepath.Abs(real)
}

func canonicalToolRule(name string) string {
	if n, deny := strings.CutPrefix(name, "!"); deny {
		return "!" + CanonicalToolName(n)
	}
	return CanonicalToolName(name)
}

func escapedSetting(value string) string {
	quoted := strconv.Quote(value)
	return quoted[1 : len(quoted)-1]
}
