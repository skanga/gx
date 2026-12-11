package safepath

import (
	"os"
	"path/filepath"
	"strings"
)

// SystemPath expands the macOS system links for /var and /tmp.
// Keep every component below those roots subject to no-follow checks.
func SystemPath(path string) string {
	for _, root := range []string{"/var", "/tmp"} {
		if path != root && !strings.HasPrefix(path, root+"/") {
			continue
		}
		link, err := os.Readlink(root)
		if err != nil {
			return path
		}
		if !filepath.IsAbs(link) {
			link = filepath.Join("/", link)
		}
		if link == "/private"+root {
			return link + strings.TrimPrefix(path, root)
		}
	}
	return path
}
