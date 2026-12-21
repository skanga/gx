package profile

import (
	"strings"

	"gx/internal/safepath"
)

// WorkspaceKey preserves settings saved under either spelling of /var or /tmp.
func WorkspaceKey[V any](layers map[string]V, path string) string {
	if _, exact := layers[path]; exact || len(layers) == 0 {
		return path
	}
	candidate := safepath.SystemPath(path)
	if candidate == path {
		short, ok := strings.CutPrefix(path, "/private")
		if !ok || safepath.SystemPath(short) != path {
			return path
		}
		candidate = short
	}
	if _, ok := layers[candidate]; ok {
		return candidate
	}
	return path
}
