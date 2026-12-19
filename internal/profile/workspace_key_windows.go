//go:build windows

package profile

import (
	"os"
	"path/filepath"
	"strings"

	"gx/internal/safepath"
)

// WorkspaceKey returns the saved spelling of this directory. Windows may
// return a DOS short name to one process and a long name to another.
func WorkspaceKey[V any](layers map[string]V, path string) string {
	if _, exact := layers[path]; exact || len(layers) == 0 || !filepath.IsAbs(path) {
		return path
	}
	target, err := safepath.LongPath(path)
	if err != nil {
		return path
	}
	var match string
	for key := range layers {
		if !strings.EqualFold(filepath.VolumeName(key), filepath.VolumeName(path)) || !filepath.IsAbs(key) {
			continue
		}
		candidate := filepath.FromSlash(key)
		if strings.Contains(candidate, "~") {
			candidate, err = safepath.LongPath(candidate)
			if err != nil {
				continue
			}
		}
		if !strings.EqualFold(candidate, target) {
			continue
		}
		// Case-sensitive Windows directories can contain distinct names that
		// compare equal above. The open directory identities disambiguate them.
		want, err := os.Stat(path)
		got, otherErr := os.Stat(key)
		if err == nil && otherErr == nil && want.IsDir() && os.SameFile(want, got) && (match == "" || key < match) {
			match = key
		}
	}
	if match != "" {
		return match
	}
	return path
}
