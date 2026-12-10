//go:build windows

package safepath

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows"
)

// LongPath expands DOS short names without resolving reparse points. A temporary
// directory may be spelled with an 8.3 component even though the handle's
// final path contains its long name.
func LongPath(path string) (string, error) {
	input, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return "", err
	}
	buf := make([]uint16, 260)
	for {
		n, err := windows.GetLongPathName(input, &buf[0], uint32(len(buf)))
		if err != nil {
			return "", err
		}
		if n < uint32(len(buf)) {
			return windows.UTF16ToString(buf[:n]), nil
		}
		buf = make([]uint16, n+1)
	}
}

// Check the kernel's final path for this handle before reading any bytes.
func Open(path string, directory bool) (*os.File, error) {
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
		if !strings.EqualFold(a, b) && strings.Contains(b, "~") {
			long, err := LongPath(path)
			if err != nil {
				f.Close()
				return nil, err
			}
			b = filepath.Clean(normalize(long))
		}
		info, err := f.Stat()
		if err != nil || !strings.EqualFold(a, b) || directory != info.IsDir() || !directory && !info.Mode().IsRegular() {
			f.Close()
			return nil, errors.New("invalid or changed file location")
		}
		return f, nil
	}
}
