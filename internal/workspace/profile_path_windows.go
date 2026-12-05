package workspace

import (
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"
)

// Expand 8.3 names without following junctions or symbolic links. The profile
// and credential file may still be absent when the workspace is opened.
func profilePathSpelling(path string) string {
	ancestor := path
	for {
		ptr, err := windows.UTF16PtrFromString(ancestor)
		if err != nil {
			return path
		}
		buf := make([]uint16, 260)
		for {
			n, err := windows.GetLongPathName(ptr, &buf[0], uint32(len(buf)))
			if err != nil {
				if !errors.Is(err, os.ErrNotExist) {
					return path
				}
				break
			}
			if n >= uint32(len(buf)) {
				buf = make([]uint16, n+1)
				continue
			}
			suffix, err := filepath.Rel(ancestor, path)
			if err != nil {
				return path
			}
			return filepath.Join(windows.UTF16ToString(buf[:n]), suffix)
		}
		parent := filepath.Dir(ancestor)
		if parent == ancestor {
			return path
		}
		ancestor = parent
	}
}
