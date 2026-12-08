package profile

import (
	"encoding/json"
	"fmt"
	"regexp"
)

const SandboxTeam = "sandbox_team"
const SandboxProject = "sandbox_project"

var resourceName = regexp.MustCompile(`^[A-Za-z0-9._-]{1,100}$`)

func ValidSandboxName(name string) bool {
	return name != "." && name != ".." && resourceName.MatchString(name)
}

// SandboxDestination reads the two profile-wide settings as a pair. An invalid
// member invalidates the selection, so it cannot select a different destination.
func SandboxDestination(root string) (team, project string, err error) {
	raw, err := SettingsJSON(root)
	if err != nil || raw == nil {
		return "", "", err
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal(raw, &doc); err != nil {
		return "", "", err
	}
	for key, target := range map[string]*string{SandboxTeam: &team, SandboxProject: &project} {
		if field, ok := doc[key]; ok {
			if json.Unmarshal(field, target) != nil || !ValidSandboxName(*target) {
				return "", "", nil
			}
		}
	}
	return team, project, nil
}

func SetSandboxName(root, key string, value *string) (bool, error) {
	if key != SandboxTeam && key != SandboxProject {
		return false, fmt.Errorf("unknown sandbox destination setting %q", key)
	}
	if value != nil && !ValidSandboxName(*value) {
		return false, fmt.Errorf("invalid value for %s (use 1 to 100 letters, digits, -, _, or .; the names . and .. are not allowed)", key)
	}
	return editSettings(root, nil, value != nil, func(doc map[string]any) (bool, error) {
		old, present := doc[key]
		if value == nil {
			delete(doc, key)
			return present, nil
		}
		doc[key] = *value
		return old != *value, nil
	})
}
