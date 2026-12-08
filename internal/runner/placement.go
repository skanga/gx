package runner

import (
	"path/filepath"
	"strings"
)

// Placement chooses the first matching command rule. An isolated folder may
// select another isolated profile but never relax isolation for a command.
func (c Config) Placement(root, command, request string) (target, notice string) {
	bestFolder := coveringFolder(c.Workspaces, root)
	folderTarget := c.Workspaces[bestFolder]
	if folderTarget == "" {
		folderTarget = "local"
	}
	isolated := strings.HasPrefix(folderTarget, "isolated")
	if isolated && request != "" {
		notice = "gx: ran isolated because of your folder rule for " + bestFolder
	}
	command = strings.Trim(command, " \t\r\n\v\f")
	for _, rule := range c.Rules {
		if (!isolated || strings.HasPrefix(rule.Runner, "isolated")) && matches(rule.Command, command) {
			if !isolated && request != "" && request != rule.Runner {
				mode, _, _ := strings.Cut(rule.Runner, ":")
				notice = "gx: ran on " + mode + " because of your rule for " + rule.Command
			}
			return rule.Runner, notice
		}
	}
	if !isolated && request != "" {
		return request, ""
	}
	return folderTarget, notice
}

// The fx patterns match bytes. Slashes and shell quoting are ordinary text.
func matches(pattern, command string) bool {
	p, s, star, restart := 0, 0, -1, 0
	for s < len(command) {
		switch {
		case p < len(pattern) && (pattern[p] == '?' || pattern[p] == command[s]):
			p++
			s++
		case p < len(pattern) && pattern[p] == '*':
			star, restart = p, s
			p++
		case star >= 0:
			restart++
			p, s = star+1, restart
		default:
			return false
		}
	}
	return strings.Trim(pattern[p:], "*") == ""
}

// Folder settings apply to nested repositories. The closest ancestor wins.
func coveringFolder[T any](entries map[string]T, root string) string {
	best := ""
	for folder := range entries {
		rel, err := filepath.Rel(folder, root)
		if err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && len(folder) > len(best) {
			best = folder
		}
	}
	return best
}
