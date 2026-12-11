package profile

import (
	"fmt"
	"regexp"
)

const SandboxTeam = "sandbox_team"
const SandboxProject = "sandbox_project"

var resourceName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)

func ValidSandboxName(name string) bool {
	return name != "." && name != ".." && resourceName.MatchString(name)
}

func SandboxDestination(root, workspace string) (team, project string, err error) {
	settings, err := ReadLaunchPreferences(root, workspace)
	team, _ = settings[SandboxTeam].Value.(string)
	project, _ = settings[SandboxProject].Value.(string)
	return team, project, err
}

func SetSandboxName(root, key string, value *string) (bool, error) {
	if key != SandboxTeam && key != SandboxProject {
		return false, fmt.Errorf("unknown sandbox destination setting %q", key)
	}
	if value != nil && !ValidSandboxName(*value) {
		return false, fmt.Errorf("invalid value for %s (use 1 to 100 letters, digits, -, _, or .; the names . and .. are not allowed)", key)
	}
	return editSettings(root, nil, value != nil, func(doc map[string]any) (bool, error) {
		cleared := removeWorkspaceOverrides(key, doc)
		old, present := doc[key]
		if value == nil {
			delete(doc, key)
			return present || cleared, nil
		}
		doc[key] = *value
		return old != *value || cleared, nil
	})
}
