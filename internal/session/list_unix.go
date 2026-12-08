//go:build !windows

package session

import "os"

func openForListing(path string) (*os.File, error) { return os.Open(path) }

func replaceSnapshot(from, to string) error { return os.Rename(from, to) }
