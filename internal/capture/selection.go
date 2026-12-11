// Package capture selects the worktree content to save in a workspace capture.
package capture

import (
	"cmp"
	"errors"
	"path/filepath"
	"slices"
	"strings"
)

const (
	maxUntrackedBytes = 2 << 20
	maxUntrackedFiles = 1000
)

type candidate struct {
	mode, object                                                    string // Index entry used for absent sparse paths and gitlinks.
	path                                                            string
	size                                                            int64
	tracked, missing, skipWorktree, newInIndex, privateKey, gitlink bool
}

type exclusion struct {
	Path   string `json:"path"`
	Reason string `json:"reason"`
}

type selection struct {
	read, keepIndex, remove []string
	excluded                []exclusion
}

// Unix path components are arbitrary bytes. filepath.Localize requires
// Unicode and also enforces the native path rules that Windows needs.
func localGitPath(path string) (string, error) {
	if !validPath(path) {
		return "", errors.New("invalid Git path")
	}
	if filepath.Separator == '/' {
		return path, nil
	}
	return filepath.Localize(path)
}

func validPath(path string) bool {
	if strings.IndexByte(path, 0) >= 0 {
		return false
	}
	for _, part := range strings.Split(path, "/") {
		if part == "" || part == "." || part == ".." || strings.EqualFold(part, ".git") {
			return false
		}
	}
	return true
}

func sensitive(path string) bool {
	// Only fold ASCII: string paths from Git may contain non-UTF-8 bytes.
	lower := []byte(path)
	for i, c := range lower {
		if c >= 'A' && c <= 'Z' {
			lower[i] += 'a' - 'A'
		}
	}
	parts := strings.Split(string(lower), "/")
	for i, folder := range parts[:len(parts)-1] {
		if folder == ".ssh" || folder == ".gnupg" || folder == ".aws" || (folder == "gcloud" && i > 0 && parts[i-1] == ".config") {
			return true
		}
	}
	base := parts[len(parts)-1]
	switch base {
	case ".env", ".envrc", ".netrc", ".npmrc", ".pgpass", ".pypirc", "auth.json", "credentials", ".git-credentials", "hosts.yml", ".htpasswd", "credentials.json", "secrets.yaml", "secrets.yml", "secrets.json", "secrets.toml", "secrets.env":
		return true
	case "config.json":
		return len(parts) > 1 && parts[len(parts)-2] == ".docker"
	case "config":
		return len(parts) > 1 && parts[len(parts)-2] == ".kube"
	}
	for _, prefix := range []string{".env.", "id_rsa", "id_ed25519", "id_ecdsa", "id_dsa"} {
		if strings.HasPrefix(base, prefix) {
			return true
		}
	}
	for _, suffix := range []string{".pem", ".key", ".p12", ".keystore", ".jks", ".tfvars", ".tfvars.json"} {
		if strings.HasSuffix(base, suffix) {
			return true
		}
	}
	return strings.HasPrefix(base, ".") && strings.HasSuffix(base, "_history") || strings.HasPrefix(base, "service-account") && strings.HasSuffix(base, ".json")
}

func generated(path string) bool {
	parts := strings.Split(path, "/")
	for _, dir := range parts[:len(parts)-1] {
		switch strings.ToLower(dir) {
		case "node_modules", "bower_components", ".yarn", ".pnpm-store", "vendor", ".venv", "venv", "env", "__pycache__", ".tox", ".nox", ".mypy_cache", ".pytest_cache", ".ruff_cache", ".gradle", ".next", ".nuxt", ".svelte-kit", ".angular", ".expo", ".turbo", ".parcel-cache", ".cache", ".dart_tool", "pods", ".terraform", ".stack-work", "dist-newstyle", "elm-stuff", "_build", "deps", ".zig-cache", "zig-out", "target", "dist", "build", "out", "obj", "coverage":
			return true
		}
	}
	return false
}

func (c candidate) untrackedReason(maxBytes int64) string {
	switch {
	case c.missing:
		return "missing"
	case c.privateKey || sensitive(c.path):
		return "sensitive"
	case c.gitlink:
		return "submodule"
	case c.size > maxBytes:
		return "too_large"
	}
	return ""
}

// selectPaths reconciles a capture index against one complete inventory.
// Both admissions and exclusions are reproducible across directory scan orders.
func selectPaths(entries []candidate, previous []string, maxBytes int64, maxFiles int) (selection, error) {
	entries = slices.Clone(entries)
	slices.SortFunc(entries, func(a, b candidate) int { return cmp.Compare(a.path, b.path) })
	var result selection
	var ordinary, generatedFiles []string
	for i, c := range entries {
		if !validPath(c.path) {
			return selection{}, errors.New("invalid capture path")
		}
		if i > 0 && c.path == entries[i-1].path {
			return selection{}, errors.New("duplicate capture path")
		}
		if c.tracked {
			switch {
			case c.newInIndex && sensitive(c.path):
				result.excluded = append(result.excluded, exclusion{c.path, "sensitive"})
				result.remove = append(result.remove, c.path)
			case !c.missing:
				result.read = append(result.read, c.path)
				if c.gitlink {
					result.excluded = append(result.excluded, exclusion{c.path, "submodule"})
				}
			case c.skipWorktree:
				result.keepIndex = append(result.keepIndex, c.path)
			default:
				result.remove = append(result.remove, c.path)
			}
		} else if reason := c.untrackedReason(maxBytes); reason != "" {
			result.excluded = append(result.excluded, exclusion{c.path, reason})
		} else if generated(c.path) {
			generatedFiles = append(generatedFiles, c.path)
		} else {
			ordinary = append(ordinary, c.path)
		}
	}
	for _, paths := range [][]string{ordinary, generatedFiles} {
		n := min(len(paths), maxFiles)
		result.read = append(result.read, paths[:n]...)
		maxFiles -= n
		for _, path := range paths[n:] {
			result.excluded = append(result.excluded, exclusion{path, "file_limit"})
		}
	}
	slices.Sort(result.read)
	slices.SortFunc(result.excluded, func(a, b exclusion) int { return cmp.Compare(a.Path, b.Path) })
	for _, path := range previous {
		if !validPath(path) {
			return selection{}, errors.New("invalid previous capture path")
		}
		_, read := slices.BinarySearch(result.read, path)
		_, keep := slices.BinarySearch(result.keepIndex, path)
		if !read && !keep {
			result.remove = append(result.remove, path)
		}
	}
	slices.Sort(result.remove)
	result.remove = slices.Compact(result.remove)
	return result, nil
}
