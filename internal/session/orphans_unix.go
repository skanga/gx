//go:build !windows && !js

package session

import (
	"context"
	"os"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/unix"
)

const sweepOpen = unix.O_RDONLY | unix.O_CLOEXEC | unix.O_DIRECTORY | unix.O_NOFOLLOW

func openSweepDir(path string) (*os.File, error) {
	return openSweepAt(unix.AT_FDCWD, path, path)
}

func openSweepChild(parent *os.File, name string) (*os.File, error) {
	return openSweepAt(int(parent.Fd()), name, filepath.Join(parent.Name(), name))
}

func openSweepAt(parent int, name, path string) (*os.File, error) {
	fd, err := unix.Openat(parent, name, sweepOpen, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(fd), path)
	info, err := f.Stat()
	if err == nil && (info.Mode().Perm()&0077 != 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid())) {
		err = unsafeSweepDir(path)
	}
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

// Walk relative to open directory descriptors. A link inside the tree is
// unlinked itself. A replaced directory or mounted filesystem is kept.
func removeSideDir(ctx context.Context, parent *os.File, name string, expected os.FileInfo) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	pfd := int(parent.Fd())
	fd, err := unix.Openat(pfd, name, sweepOpen, 0)
	if err != nil {
		return err
	}
	child := os.NewFile(uintptr(fd), filepath.Join(parent.Name(), name))
	defer child.Close()
	stat, err := child.Stat()
	if err != nil {
		return err
	}
	parentStat, err := parent.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(stat, expected) || !stat.ModTime().Equal(expected.ModTime()) || parentStat.Sys().(*syscall.Stat_t).Dev != stat.Sys().(*syscall.Stat_t).Dev {
		return unsafeSweepDir(child.Name())
	}
	entries, err := child.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		if entry.IsDir() {
			var info os.FileInfo
			info, err = entry.Info()
			if err == nil {
				err = removeSideDir(ctx, child, entry.Name(), info)
			}
		} else {
			err = unix.Unlinkat(fd, entry.Name(), 0)
		}
		if err != nil {
			return err
		}
	}
	return unix.Unlinkat(pfd, name, unix.AT_REMOVEDIR)
}
