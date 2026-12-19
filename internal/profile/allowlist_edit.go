package profile

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
)

// EditAllowlist changes the selected settings scope under the settings writer
// lock. Older gx profiles keep their allowlist file until settings take over.
func EditAllowlist(storage, launchDir, repo, scope, op string, rule Rule, group string) error {
	_, err := EditAllowlistWithCount(storage, launchDir, repo, scope, op, rule, group)
	return err
}

// EditAllowlistWithCount counts removed rules under the same lock as the edit.
func EditAllowlistWithCount(storage, launchDir, repo, scope, op string, rule Rule, group string) (int, error) {
	removed := 0
	_, err := editSettings(storage, nil, true, func(doc map[string]any) (bool, error) {
		node := doc
		workspaces, _ := doc["workspaces"].(map[string]any)
		key := WorkspaceKey(workspaces, launchDir)
		if scope == "workspace" {
			if doc["workspaces"] != nil && workspaces == nil {
				return false, ErrInvalidSettingsFormat
			}
			node, _ = workspaces[key].(map[string]any)
			if workspaces[key] != nil && node == nil {
				return false, ErrInvalidSettingsFormat
			}
		}
		if _, defined := node["permission"]; !defined && (scope == "global" || doc["permission"] == nil) {
			_, err := os.Lstat(filepath.Join(storage, RulesFile))
			if err == nil {
				return false, UpdateRules(storage, repo, scope, func(old []Rule) []Rule {
					next := editLegacyAllowlist(old, op, rule, group)
					removed = max(0, len(old)-len(next))
					return next
				})
			}
			if !errors.Is(err, os.ErrNotExist) {
				return false, err
			}
		}
		if node == nil {
			if op != "add" {
				return false, nil
			}
			node = map[string]any{}
			if workspaces == nil {
				workspaces = map[string]any{}
				doc["workspaces"] = workspaces
			}
			workspaces[key] = node
		}
		perms, ok := node["permission"].(map[string]any)
		if !ok {
			if _, exists := node["permission"]; exists {
				return false, fmt.Errorf("permission: %w", ErrInvalidSettingsFormat)
			}
			if op != "add" {
				return false, nil
			}
			perms = map[string]any{}
			node["permission"] = perms
		}
		changed, err := editPermissionObject(node, perms, op, rule, group)
		if op != "add" {
			removed = changed
		}
		return changed > 0, err
	})
	if err != nil {
		return 0, err
	}
	return removed, nil
}

func editLegacyAllowlist(old []Rule, op string, rule Rule, group string) []Rule {
	if op == "reset" {
		return slices.DeleteFunc(old, func(r Rule) bool { return r.Action == "allow" && resetCategory(group, r.Permission) })
	}
	index := slices.IndexFunc(old, func(r Rule) bool { return r.Permission == rule.Permission && r.Pattern == rule.Pattern })
	if index >= 0 {
		if op == "remove" {
			return slices.Delete(old, index, index+1)
		}
		old[index] = rule
	} else if op == "add" {
		old = append(old, rule)
	}
	return old
}

func editPermissionObject(node, perms map[string]any, op string, rule Rule, group string) (int, error) {
	switch op {
	case "add":
		entries, ok := perms[rule.Permission].(map[string]any)
		if !ok {
			entries = map[string]any{}
			if value, exists := perms[rule.Permission]; exists {
				label, ok := value.(string)
				if !ok {
					return 0, ErrInvalidSettingsFormat
				}
				if rule.Pattern == "*" && permissionLabel(label) == rule.Action {
					return 0, nil
				}
				entries["*"] = value
				entries[rule.Pattern] = rule.Action
				// Preserve the scalar default as the first entry. The
				// specific rule must win even if its key sorts before "*".
				raw, err := encodeSettings([]byte(`{"*":null}`), entries)
				if err != nil {
					return 0, err
				}
				perms[rule.Permission] = json.RawMessage(raw)
				return 1, nil
			}
			perms[rule.Permission] = entries
		}
		if label, ok := entries[rule.Pattern].(string); ok && permissionLabel(label) == rule.Action {
			return 0, nil
		}
		entries[rule.Pattern] = rule.Action
		return 1, nil
	case "remove":
		category := permissionKey(perms, rule.Permission)
		entries, _ := perms[category].(map[string]any)
		pattern := permissionKey(entries, rule.Pattern)
		if _, ok := entries[pattern]; !ok {
			return 0, nil
		}
		delete(entries, pattern)
		if len(entries) == 0 {
			delete(perms, category)
		}
		return 1, nil
	case "reset":
		changed := 0
		for name, value := range perms {
			if !resetCategory(group, trimPermissionKey(name)) {
				continue
			}
			switch entries := value.(type) {
			case string:
				if permissionLabel(entries) == "allow" {
					delete(perms, name)
					changed++
				}
			case map[string]any:
				for pattern, action := range entries {
					if label, ok := action.(string); ok && permissionLabel(label) == "allow" {
						delete(entries, pattern)
						changed++
						if len(entries) == 0 {
							delete(perms, name)
						}
					}
				}
			}
		}
		if changed > 0 && len(perms) == 0 {
			delete(node, "permission")
		}
		return changed, nil
	}
	return 0, fmt.Errorf("unknown allowlist operation %q", op)
}

func permissionKey(values map[string]any, name string) string {
	if _, ok := values[name]; ok {
		return name
	}
	for key := range values {
		if trimPermissionKey(key) == name {
			return key
		}
	}
	return name
}

func resetCategory(group, category string) bool {
	if group == "all" {
		return true
	}
	switch category {
	case "bash":
		return group == "command"
	case "url", "open_url", "browser_navigate":
		return group == "url"
	case "web_fetch":
		return group == "web-fetch-domain"
	case "*":
		return false
	default:
		return group == "tool"
	}
}
