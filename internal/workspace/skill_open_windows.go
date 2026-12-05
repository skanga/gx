//go:build windows

package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// Check the kernel's final path for this handle before reading any bytes.
func openSkillPath(path string, directory bool) (*os.File, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	buf := make([]uint16, 260)
	for {
		n, err := windows.GetFinalPathNameByHandle(windows.Handle(f.Fd()), &buf[0], uint32(len(buf)), 0)
		if err != nil {
			f.Close()
			return nil, err
		}
		if n >= uint32(len(buf)) {
			buf = make([]uint16, n+1)
			continue
		}
		actual := windows.UTF16ToString(buf[:n])
		normalize := func(p string) string {
			if strings.HasPrefix(p, `\\?\UNC\`) {
				return `\\` + p[8:]
			}
			return strings.TrimPrefix(p, `\\?\`)
		}
		a, b := filepath.Clean(normalize(actual)), filepath.Clean(normalize(path))
		info, err := f.Stat()
		if err != nil || !strings.EqualFold(a, b) || directory != info.IsDir() || !directory && !info.Mode().IsRegular() {
			f.Close()
			return nil, errors.New("invalid or changed skill location")
		}
		return f, nil
	}
}
