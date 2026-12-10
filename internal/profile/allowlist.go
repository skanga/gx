package profile

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"gx/internal/filelock"
)

const RulesFile = "allowlist.json"

type Rule struct {
	Permission string `json:"permission"`
	Pattern    string `json:"pattern"`
	Action     string `json:"action"`
}

// WebFetchDomainPattern returns the exact domain identity used by web_fetch.
func WebFetchDomainPattern(raw string) (string, bool) {
	host := strings.TrimSuffix(strings.TrimPrefix(raw, "domain:"), ".")
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		ip, err := netip.ParseAddr(host[1 : len(host)-1])
		if err != nil || !ip.Is6() || ip.Zone() != "" || host != strings.ToLower(host) {
			return "", false
		}
	} else {
		for _, label := range strings.Split(host, ".") {
			if label == "" || strings.Trim(label, "abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789-") != "" {
				return "", false
			}
		}
	}
	return "domain:" + strings.ToLower(host), true
}

type ruleFile struct {
	Global     []Rule            `json:"global,omitempty"`
	Workspaces map[string][]Rule `json:"workspaces,omitempty"`
}

func readRuleFile(root string) (ruleFile, error) {
	var file ruleFile
	path := filepath.Join(root, RulesFile)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return file, nil
	}
	if err != nil {
		return file, err
	}
	if !info.Mode().IsRegular() {
		return file, fmt.Errorf("invalid allowlist file %s", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return file, err
	}
	err = json.Unmarshal(raw, &file)
	return file, err
}

func Rules(root, repo, scope string) ([]Rule, error) {
	rules, _, err := legacyRuleScope(root, repo, scope)
	return rules, err
}

func legacyRuleScope(root, repo, scope string) ([]Rule, string, error) {
	file, err := readRuleFile(root)
	if err != nil {
		return nil, "", err
	}
	local := file.Workspaces[WorkspaceKey(file.Workspaces, repo)]
	origin := "global"
	rules := file.Global
	if scope == "workspace" || (scope == "effective" && len(local) > 0) {
		origin = "workspace"
		rules = local
	}
	for _, r := range rules {
		if strings.HasPrefix(r.Permission, "mcp_") && r.Pattern != "" && (r.Action == "deny" || r.Action == "allow" || r.Action == "ask") {
			continue
		}
		valid := false
		switch r.Permission {
		case "bash", "url", "web_fetch":
			valid = r.Pattern != ""
		case "read", "edit", "glob", "grep", "skill", "terminal", "shell", "toolbox", "subagent", "web_search", "read_tool_result", "vision", "monitor", "ask_user_question":
			valid = r.Pattern == "*"
		}
		if !valid || r.Action != "allow" {
			return nil, "", fmt.Errorf("unsupported permission rule in %s", RulesFile)
		}
	}
	return rules, origin, nil
}

// Serialize the read-modify-replace so concurrent clients cannot lose a rule.
func UpdateRules(root, repo, scope string, edit func([]Rule) []Rule) error {
	if err := os.MkdirAll(root, 0700); err != nil {
		return err
	}
	lock, err := filelock.Try(filepath.Join(root, RulesFile+".lock"))
	if err != nil {
		return err
	}
	defer lock.Close()
	file, err := readRuleFile(root)
	if err != nil {
		return err
	}
	prev := file.Global
	if scope == "workspace" {
		repo = WorkspaceKey(file.Workspaces, repo)
		prev = file.Workspaces[repo]
	}
	next := edit(slices.Clone(prev))
	if slices.Equal(prev, next) {
		return nil
	}
	if scope == "workspace" {
		if file.Workspaces == nil {
			file.Workspaces = make(map[string][]Rule)
		}
		if len(next) == 0 {
			delete(file.Workspaces, repo)
		} else {
			file.Workspaces[repo] = next
		}
	} else {
		file.Global = next
	}
	f, err := os.CreateTemp(root, ".allowlist-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if err = json.NewEncoder(f).Encode(file); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), filepath.Join(root, RulesFile)); err != nil {
		return err
	}
	return filelock.SyncDir(root)
}
