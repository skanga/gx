package profile

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path/filepath"

	"gx/internal/jsonwire"
)

var ErrFXProfileUnavailable = errors.New("profile_unavailable")

// FXProfileBinding records the restrictions at spawn. A missing block in an
// older journal means the named profile must be looked up again at resume.
type FXProfileBinding struct {
	Version int       `json:"v"`
	Source  string    `json:"from"`
	Mod     string    `json:"mod,omitempty"`
	Mode    string    `json:"permission_mode,omitempty"`
	Tools   *NameList `json:"tools,omitempty"`
	Servers *NameList `json:"mcp_servers,omitempty"`
}

func ImportFXAgent(spawn json.RawMessage) (*AgentProfile, error) {
	var data map[string]json.RawMessage
	if err := json.Unmarshal(spawn, &data); err != nil {
		return nil, err
	}
	var name string
	if raw := data["profile"]; raw != nil {
		if err := json.Unmarshal(raw, &name); err != nil {
			return nil, err
		}
	}
	if name == "" {
		return &AgentProfile{Name: "main"}, nil
	}
	if !ValidAgentProfileName(name) {
		return nil, fmt.Errorf("invalid fx profile name %q", name)
	}
	p := &AgentProfile{Name: name, FX: &FXProfileBinding{}}
	if jsonwire.ValidWithinDepth(string(spawn), 64) {
		if b := parseFXBinding(data["started_with"]); b != nil {
			p.FX = b
			b.applyRules(p)
		}
	}
	return p, nil
}

func parseFXBinding(raw []byte) *FXProfileBinding {
	var b FXProfileBinding
	if !jsonwire.Valid(raw) || json.Unmarshal(raw, &b) != nil || b.Version != 1 {
		return nil
	}
	switch b.Source {
	case "home", "project", "mod", "builtin":
	default:
		return nil
	}
	if (b.Source == "mod") != (b.Mod != "") || b.Mod != "" && !modName.MatchString(b.Mod) {
		return nil
	}
	if b.Mode != "" && (b.Source != "home" || b.Mode != "auto" && b.Mode != "ask" && b.Mode != "yolo") {
		return nil
	}
	if b.Source == "builtin" && (b.Tools != nil || b.Servers != nil) {
		return nil
	}
	for _, list := range []*NameList{b.Tools, b.Servers} {
		if list == nil {
			continue
		}
		for _, entry := range *list {
			if len(entry) == 0 || len(entry) > 256 {
				return nil
			}
		}
	}
	// Compare decoded tokens to preserve field order while accepting equivalent
	// string escapes and whitespace, as the fx encoder does.
	var canonical bytes.Buffer
	enc := json.NewEncoder(&canonical)
	enc.SetEscapeHTML(false)
	if enc.Encode(b) != nil || canonical.Len()-1 > 3072 {
		return nil
	}
	input := json.NewDecoder(bytes.NewReader(raw))
	want := json.NewDecoder(&canonical)
	input.UseNumber()
	want.UseNumber()
	for {
		value, err := input.Token()
		expected, end := want.Token()
		if err == io.EOF && end == io.EOF {
			break
		}
		if err != nil || end != nil || value != expected {
			return nil
		}
	}
	return &b
}

func (p AgentProfile) ResolveFX(storage, repo string) (AgentProfile, error) {
	b := p.FX
	if b == nil {
		return p, nil
	}
	if !ValidAgentProfileName(p.Name) {
		return p, fmt.Errorf("invalid fx profile name %q", p.Name)
	}
	base := AgentProfile{Name: p.Name}
	var err error
	switch b.Source {
	case "":
		base, err = loadAgent(storage, repo, p.Name, ".fx")
		if err != nil {
			return p, fmt.Errorf("%w: %w. Restore the profile, or close this subagent and start a new one, which loses its conversation", ErrFXProfileUnavailable, err)
		}
	case "builtin", "home", "project", "mod":
		b.applyRules(&base)
		// A missing or malformed prompt source leaves the saved rules intact.
		if current, err := b.promptSource(storage, repo, p.Name); err == nil {
			base.Prompt, base.Replace = current.Prompt, current.Replace
		}
	default:
		return p, fmt.Errorf("unknown fx profile source %q", b.Source)
	}
	base.FX = b
	if p.FXModeOverride != "" {
		base.FXModeOverride, base.Mode = p.FXModeOverride, p.FXModeOverride
	}
	base.Provider, base.Model, base.Effort, base.Speed = p.Provider, p.Model, p.Effort, p.Speed
	return base, nil
}

func (b FXProfileBinding) applyRules(p *AgentProfile) {
	if b.Tools != nil {
		p.Tools = make(NameList, len(*b.Tools))
		for i, name := range *b.Tools {
			p.Tools[i] = canonicalToolRule(name)
		}
	}
	if b.Servers != nil {
		p.Servers = *b.Servers
	}
	p.Mode = b.Mode
	if p.Mode == "yolo" {
		p.Mode = "full-access"
	}
}

func (b FXProfileBinding) promptSource(storage, repo, name string) (AgentProfile, error) {
	var empty AgentProfile
	if name == "main" {
		return empty, nil
	}
	switch b.Source {
	case "home":
		return readAgent(name, filepath.Join(storage, "agents", name), "", true)
	case "project":
		return readAgent(name, filepath.Join(repo, ".fx", "agents", name), repo, true)
	case "mod":
		if !ModsEnabled(storage) {
			return empty, nil
		}
		root, err := filepath.EvalSymlinks(filepath.Join(storage, "mods"))
		if err != nil {
			return empty, err
		}
		dir, _, pin := pinEnabledMod(root, b.Mod)
		if pin == nil {
			return empty, nil
		}
		defer pin.Close()
		return readAgent(name, filepath.Join(dir, "agents", name), dir, true)
	default:
		return empty, nil
	}
}
