package profile

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"gx/internal/safepath"
)

type ModSource struct {
	Source *string `json:"source"`
	Ref    *string `json:"ref"`
	Commit *string `json:"commit"`
	Pinned bool    `json:"pinned"`
}

type ListedMod struct {
	Name    string  `json:"name"`
	Version *string `json:"version"`
	Status  string  `json:"status"`
	On      bool    `json:"on"`
	ModSource
	Path  *string `json:"path"`
	Error *string `json:"error"`
}

type ModList struct {
	Kind      string      `json:"kind"`
	Count     int         `json:"count"`
	OverLimit bool        `json:"over_limit"`
	Mods      []ListedMod `json:"mods"`
}

func ListMods(storage string) (ModList, error) {
	result := ModList{Kind: "mod_list", Mods: []ListedMod{}}
	if !modsEnabled(storage) {
		return result, errors.New("enable experimental.mods in settings.json to manage mods")
	}
	root, err := filepath.Abs(filepath.Join(storage, "mods"))
	if err != nil {
		return result, err
	}
	names, over, err := installedModNames(root)
	if err != nil {
		return result, err
	}
	result.OverLimit = over
	for _, name := range names {
		row := ListedMod{Name: name}
		if problem := row.inspect(root); problem != "" {
			row.Status = "broken"
			row.Error = &problem
		}
		result.Mods = append(result.Mods, row)
	}
	result.Count = len(result.Mods)
	return result, nil
}

func (m *ListedMod) inspect(root string) string {
	link := filepath.Join(root, m.Name)
	info, onErr := os.Lstat(link)
	off, offErr := os.Lstat(link + ".off")
	m.On = onErr == nil && offErr != nil
	if !modName.MatchString(m.Name) {
		return "invalid mod name."
	}
	if onErr != nil {
		link += ".off"
		info = off
	}
	dir, resolveErr := filepath.EvalSymlinks(link)
	if resolveErr == nil {
		m.ModSource = readModSource(dir)
	}
	if onErr == nil && offErr == nil {
		return "mod has both enabled and disabled links."
	}
	if info == nil {
		return "mod link is broken."
	}
	if info.Mode()&os.ModeSymlink == 0 {
		return "mod entry is not a symbolic link."
	}
	if resolveErr != nil {
		return "mod link is broken."
	}
	st, err := os.Stat(dir)
	if err != nil || !st.IsDir() {
		return "mod link is broken."
	}
	data, err := readModManifest(dir)
	if errors.Is(err, os.ErrNotExist) {
		return "mod.json is missing."
	}
	if err != nil {
		return "could not read mod.json."
	}
	var manifest struct{ Name, Version string }
	if json.Unmarshal(data, &manifest) != nil || !modName.MatchString(manifest.Name) || !validModManifest(manifest.Name, data) {
		return "mod.json is invalid."
	}
	if manifest.Name != m.Name {
		return "mod.json names a different mod."
	}
	m.Version = &manifest.Version
	m.Path = &link
	m.Status = "off"
	if m.On {
		m.Status = "on"
	}
	return ""
}

var sourceRef = regexp.MustCompile(`^[A-Za-z0-9._+][A-Za-z0-9._+/-]{0,199}$`)
var sourceCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)

func readModSource(dir string) ModSource {
	var empty ModSource
	f, err := safepath.Open(filepath.Join(dir, ".fx-mod-source.json"), false)
	if err != nil {
		return empty
	}
	defer f.Close()
	const limit = 16 << 10
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) > limit || !utf8.Valid(data) || !json.Valid(data) {
		return empty
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	if tok, _ := dec.Token(); tok != json.Delim('{') {
		return empty
	}
	var record ModSource
	seen := map[string]bool{}
	for dec.More() {
		tok, _ := dec.Token()
		key := tok.(string)
		if seen[key] {
			return empty
		}
		seen[key] = true
		switch key {
		case "source":
			err = dec.Decode(&record.Source)
		case "ref":
			err = dec.Decode(&record.Ref)
		case "commit":
			err = dec.Decode(&record.Commit)
		case "pinned":
			var v *bool
			err = dec.Decode(&v)
			if v == nil {
				return empty
			}
			record.Pinned = *v
		default:
			return empty
		}
		if err != nil {
			return empty
		}
	}
	if len(seen) != 4 || record.Source == nil || len(*record.Source) == 0 || len(*record.Source) > 1024 || strings.IndexFunc(*record.Source, func(r rune) bool { return r < 32 || r == 127 }) >= 0 {
		return empty
	}
	if record.Ref != nil && (!sourceRef.MatchString(*record.Ref) || strings.Contains(*record.Ref, "..")) {
		return empty
	}
	if record.Commit != nil && !sourceCommit.MatchString(*record.Commit) {
		return empty
	}
	if record.Pinned != (record.Ref != nil) {
		return empty
	}
	return record
}
