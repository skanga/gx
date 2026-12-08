package profile

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gx/internal/safepath"
)

type AgentCompletion struct {
	AgentProfile
	Source string
}

// AgentCompletions reads profile settings only. Opening a menu must not read
// prompt files or scan an unbounded repository directory.
func AgentCompletions(storage, repo string) ([]AgentCompletion, bool) {
	found := map[string]AgentCompletion{"main": {AgentProfile: AgentProfile{Name: "main"}}}
	seen := map[string]string{"main": "builtin"}
	remaining, budget := 128, 1<<20
	limited := false
	scan := func(dir, within, source string) {
		if remaining < 0 {
			return
		}
		dir, err := agentPath(dir, within)
		if err != nil {
			return
		}
		f, err := safepath.Open(dir, true)
		if err != nil {
			return
		}
		defer f.Close()
		entries, _ := f.ReadDir(remaining + 1)
		for _, entry := range entries {
			remaining--
			if remaining < 0 || budget <= 0 {
				limited = true
				break
			}
			name := entry.Name()
			if !ValidAgentProfileName(name) {
				continue
			}
			previous, exists := seen[name]
			if exists && (previous == "builtin" || previous == "" || source == "project") {
				continue
			}
			path := filepath.Join(dir, name, "profile.json")
			path, err := agentPath(path, within)
			if errors.Is(err, os.ErrNotExist) {
				continue
			}
			if exists {
				delete(found, name) // Multiple enabled mods define this name.
				continue
			}
			seen[name] = source
			if err != nil {
				continue
			}
			file, err := safepath.Open(path, false)
			if err != nil {
				continue
			}
			info, err := file.Stat()
			if err != nil || info.Size() > int64(min(64<<10, budget)) {
				file.Close()
				limited = true
				continue
			}
			maxRead := min((64<<10)+1, budget)
			data, err := io.ReadAll(io.LimitReader(file, int64(maxRead)))
			file.Close()
			budget -= len(data)
			if err != nil || len(data) > 64<<10 {
				limited = true
				continue
			}
			if budget == 0 {
				limited = true
			}
			profile, err := parseAgentSettings(name, data, within != "", false)
			if err == nil {
				found[name] = AgentCompletion{profile, source}
			}
		}
	}
	scan(filepath.Join(storage, "agents"), "", "")
	release := pinModEntries(storage, func(mod PinnedMod) bool {
		scan(filepath.Join(mod.Path, "agents"), mod.Path, "mod "+mod.Name)
		return false
	})
	release()
	scan(filepath.Join(repo, ".gx", "agents"), repo, "project")
	if _, seenAgent := seen["agent"]; !seenAgent {
		found["agent"] = AgentCompletion{AgentProfile: AgentProfile{Name: "agent"}}
	}
	var rows []AgentCompletion
	for _, row := range found {
		rows = append(rows, row)
	}
	slices.SortFunc(rows, func(a, b AgentCompletion) int { return strings.Compare(a.Name, b.Name) })
	return rows, limited
}
