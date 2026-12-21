//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package workspace

import "golang.org/x/sys/unix"

func stampStartupFile(path string) startupFile {
	f := startupFile{path: path}
	var stat unix.Stat_t
	if unix.Stat(path, &stat) == nil {
		f.inode = uint64(stat.Ino)
		f.device = uint64(stat.Dev)
		f.size = stat.Size
		f.mtime = stat.Mtim.Nano()
		f.ctime = stat.Ctim.Nano()
	}
	return f
}
