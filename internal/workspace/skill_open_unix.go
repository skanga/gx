//go:build linux || darwin

package workspace

import (
	"errors"
	"os"
	"strings"

	"golang.org/x/sys/unix"
)

// Walk the canonical path from a pinned directory. A link introduced after
// discovery cannot redirect an intermediate component or the final open.
func openSkillPath(path string, directory bool) (*os.File, error) {
	flags := unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
	fd, err := unix.Open("/", flags|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
	for i, part := range parts {
		if part == "" {
			continue
		}
		mode := flags
		if directory || i < len(parts)-1 {
			mode |= unix.O_DIRECTORY
		}
		if i == len(parts)-1 && !directory {
			var st unix.Stat_t
			err := unix.Fstatat(fd, part, &st, unix.AT_SYMLINK_NOFOLLOW)
			if err != nil || st.Mode&unix.S_IFMT != unix.S_IFREG {
				unix.Close(fd)
				if err == nil {
					err = errors.New("not a regular skill file")
				}
				return nil, &os.PathError{Op: "stat", Path: path, Err: err}
			}
		}
		next, err := unix.Openat(fd, part, mode, 0)
		unix.Close(fd)
		if err != nil {
			return nil, &os.PathError{Op: "open", Path: path, Err: err}
		}
		fd = next
	}
	return os.NewFile(uintptr(fd), path), nil
}
