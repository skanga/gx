//go:build !unix

package workspace

import "runtime"

const gitMetadataFlags = 0

func hostOperatingSystem() string { return runtime.GOOS }
