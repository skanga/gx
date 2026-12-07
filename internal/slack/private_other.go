//go:build !unix

package slack

import "os"

// The reference uses Unix owner-only files to store workspace bot tokens.
func privateRecord(os.FileInfo) bool { return false }

func privateDirectory(os.FileInfo) bool { return false }
