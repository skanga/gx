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
	"strings"
	"unicode"
	"unicode/utf8"

	"gx/internal/model"
	"gx/internal/safepath"
)

type NameList []string

func (l NameList) Allows(name string) bool {
	return l == nil || !slices.Contains(l, "!"+name) && (slices.Contains(l, "*") || slices.Contains(l, name))
}

type AgentProfile struct {
	Provider                          string `json:",omitempty"` // The provider selected when a child was created.
	Name, Model, Mode, Effort, Prompt string
	Replace                           bool
	Tools, Servers                    NameList
}

var agentName = regexp.MustCompile("^[a-z0-9_-]{1,64}$")

func ValidAgentProfileName(name string) bool { return agentName.MatchString(name) }

func LoadAgent(storage, repo, name string) (AgentProfile, error) {
	p := AgentProfile{Name: name}
	if !ValidAgentProfileName(name) {
		return p, fmt.Errorf("invalid agent profile name %q", name)
	}
	if name == "main" {
		return p, nil
	}
	home := filepath.Join(storage, "agents", name)
	if found, err := readAgent(name, home, ""); !errors.Is(err, os.ErrNotExist) {
		return found, err
	}
	if mod, ok, err := loadModAgent(storage, name); ok || err != nil {
		return mod, err
	}
	project := filepath.Join(repo, ".gx", "agents", name)
	if found, err := readAgent(name, project, repo); !errors.Is(err, os.ErrNotExist) {
		return found, err
	}
	if name == "agent" {
		return p, nil
	}
	return p, fmt.Errorf("no profile named %q", name)
}

func readAgent(name, dir, within string) (AgentProfile, error) {
	p := AgentProfile{Name: name}
	data, err := agentFile(filepath.Join(dir, "profile.json"), within, 64<<10)
	if err != nil {
		return p, err
	}
	var fields map[string]json.RawMessage
	if !utf8.Valid(data) || json.Unmarshal(data, &fields) != nil || fields == nil {
		return p, fmt.Errorf("profile %q: profile.json must be a JSON object", name)
	}
	var description, promptMode string
	for k, raw := range fields {
		var dst *string
		switch k {
		case "description":
			dst = &description
		case "model":
			dst = &p.Model
		case "permission_mode":
			if within != "" {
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
				return p, fmt.Errorf("profile %q: %s must be a list of names", name, k)
			}
			for i, v := range list {
				if v == "" || len(v) > 256 {
					return p, fmt.Errorf("profile %q: invalid %s entry", name, k)
				}
				if k == "tools" {
					prefix := ""
					if strings.HasPrefix(v, "!") {
						prefix = "!"
						v = v[1:]
					}
					list[i] = prefix + CanonicalToolName(v)
				}
			}
			if k == "tools" {
				p.Tools = list
			} else {
				p.Servers = list
			}
			continue
		default:
			continue
		}
		if json.Unmarshal(raw, dst) != nil || *dst == "" {
			return p, fmt.Errorf("profile %q: %s must be a non-empty string", name, k)
		}
	}
	if p.Effort != "" {
		level, err := model.ParseEffort(p.Effort)
		if err != nil {
			return p, err
		}
		p.Effort = level
	}
	if description == "" {
		return p, fmt.Errorf("profile %q needs a description", name)
	}
	if p.Model != "" && (len(p.Model) > 1024 || strings.TrimSpace(p.Model) != p.Model || strings.IndexFunc(p.Model, unicode.IsControl) >= 0) {
		return p, fmt.Errorf("profile %q: invalid model", name)
	}
	if p.Mode != "" && !ValidMode(p.Mode) {
		return p, fmt.Errorf("profile %q: unknown permission mode %q", name, p.Mode)
	}
	if promptMode != "" && promptMode != "append" && promptMode != "replace" {
		return p, fmt.Errorf("profile %q: prompt must be append or replace", name)
	}
	p.Replace = promptMode == "replace"
	prompt, err := agentFile(filepath.Join(dir, "prompt.md"), within, 256<<10)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return p, err
	}
	p.Prompt = strings.TrimSpace(string(prompt))
	return p, nil
}

func agentFile(path, within string, limit int64) ([]byte, error) {
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	if within != "" {
		root, err := filepath.EvalSymlinks(within)
		if err != nil {
			return nil, err
		}
		rel, err := filepath.Rel(root, real)
		if err != nil || !filepath.IsLocal(rel) {
			return nil, fmt.Errorf("profile file %s links outside the repository", path)
		}
	}
	real, err = filepath.Abs(real)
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
