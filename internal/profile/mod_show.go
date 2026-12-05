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

	"gx/internal/filelock"
	"gx/internal/safepath"
)

type ModProfile struct {
	Name    string `json:"name"`
	Ignored bool   `json:"permission_mode_ignored"`
}
type ModShow struct {
	Kind string `json:"kind"`
	ListedMod
	Description  string        `json:"description"`
	Skills       []string      `json:"skills"`
	SkillsMore   int           `json:"skills_more_count"`
	Profiles     []ModProfile  `json:"profiles"`
	ProfilesMore int           `json:"profiles_more_count"`
	Themes       []string      `json:"themes"`
	ThemesMore   int           `json:"themes_more_count"`
	Providers    []ModProvider `json:"providers"`
	MCP          []ModServer   `json:"mcp"`
}

var ErrModMissing = errors.New("mod not found")
var ErrModName = errors.New("Mod name must use lowercase letters, digits, and hyphens only.")
var themeName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

func ShowMod(storage, name string) (ModShow, error) {
	s := ModShow{Kind: "mod_show", ListedMod: ListedMod{Name: name}, Skills: []string{}, Themes: []string{}, Profiles: []ModProfile{}, Providers: []ModProvider{}, MCP: []ModServer{}}
	if !ModsEnabled(storage) {
		return s, errors.New("enable experimental.mods in settings.json to manage mods")
	}
	if !modName.MatchString(name) {
		return s, ErrModName
	}
	root, err := filepath.Abs(filepath.Join(storage, "mods"))
	if err != nil {
		return s, err
	}
	live := filepath.Join(root, name)
	for attempt := 0; attempt < 8; attempt++ {
		if _, err := os.Lstat(live); errors.Is(err, os.ErrNotExist) {
			if _, err = os.Lstat(live + ".off"); errors.Is(err, os.ErrNotExist) {
				return s, ErrModMissing
			}
		}
		s.ListedMod = ListedMod{Name: name}
		if problem := s.inspect(root); problem != "" {
			s.Status = "broken"
			s.Error = &problem
			return s, nil
		}
		dir, err := filepath.EvalSymlinks(*s.Path)
		if err != nil {
			continue
		}
		if s.On {
			target, err := os.Readlink(live)
			token, ok := strings.CutPrefix(filepath.ToSlash(target), ".store/"+name+"-")
			canonical, rootErr := filepath.EvalSymlinks(root)
			if err != nil || !ok || !modToken.MatchString(token) || rootErr != nil || filepath.Join(canonical, target) != dir {
				problem := "mod link is broken."
				s.Status = "broken"
				s.Path = nil
				s.Version = nil
				s.Error = &problem
				return s, nil
			}
			pin, err := pinMod(canonical, filepath.Base(dir))
			if err != nil {
				return s, err
			}
			current, err := os.Readlink(live)
			if err != nil || current != target {
				pin.Close()
				continue
			}
			defer pin.Close()
		}
		data, err := readModManifest(dir)
		if err != nil {
			return s, err
		}
		var m struct {
			Name, Version, Description string
			Providers, MCP             json.RawMessage
		}
		if !validModManifest(name, data) || json.Unmarshal(data, &m) != nil {
			return s, fmt.Errorf("mod.json changed during inspection")
		}
		s.Version = &m.Version
		s.Description = m.Description
		s.ModSource = readModSource(dir)
		s.scanAssets(dir)
		s.Providers, s.Error = modProviders(m.Providers, live)
		s.MCP = modServers(m.MCP)
		return s, nil
	}
	return s, filelock.ErrBusy
}

func assetNames(dir, kind string) ([]string, int) {
	names := []string{}
	more := 0
	f, err := safepath.Open(filepath.Join(dir, kind), true)
	if err != nil {
		return names, 0
	}
	defer f.Close()
	for {
		entries, err := f.ReadDir(64)
		for _, e := range entries {
			name := e.Name()
			switch kind {
			case "skills":
				if !e.IsDir() || strings.HasPrefix(name, ".") {
					continue
				}
				path := filepath.Join(dir, kind, name, "SKILL.md")
				st, err := os.Lstat(path)
				if err != nil || !st.Mode().IsRegular() {
					continue
				}
			case "agents":
				if !e.IsDir() || !agentName.MatchString(name) || name == "main" {
					continue
				}
			case "themes":
				var ok bool
				name, ok = strings.CutSuffix(name, ".json")
				if !ok || !e.Type().IsRegular() || !themeName.MatchString(name) || name == "." || name == ".." {
					continue
				}
			}
			if len(names) == 256 {
				more++
				continue
			}
			names = append(names, name)
		}
		if err != nil {
			break
		}
	}
	slices.Sort(names)
	return names, more
}

func (s *ModShow) scanAssets(dir string) {
	s.Skills, s.SkillsMore = assetNames(dir, "skills")
	s.Themes, s.ThemesMore = assetNames(dir, "themes")
	names, more := assetNames(dir, "agents")
	s.ProfilesMore = more
	for _, name := range names {
		s.Profiles = append(s.Profiles, ModProfile{name, profileSetsMode(filepath.Join(dir, "agents", name, "profile.json"))})
	}
}

func profileSetsMode(path string) bool {
	f, err := safepath.Open(path, false)
	if err != nil {
		return false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, 65537))
	var fields map[string]json.RawMessage
	return err == nil && len(data) <= 65536 && json.Unmarshal(data, &fields) == nil && fields["permission_mode"] != nil
}
