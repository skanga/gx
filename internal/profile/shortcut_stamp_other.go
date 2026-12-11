//go:build !linux && !dragonfly && !openbsd && !solaris && !darwin && !freebsd && !netbsd

package profile

import "os"

func shortcutChangeTime(os.FileInfo) int64 { return 0 }
