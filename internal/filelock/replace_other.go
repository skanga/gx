//go:build !windows

package filelock

import "os"

// ReplacePath atomically installs a staged file on the same filesystem.
func ReplacePath(source, target string) error { return os.Rename(source, target) }
