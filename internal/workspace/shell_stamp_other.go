//go:build !linux && !darwin && !freebsd && !netbsd && !openbsd && !dragonfly

package workspace

func stampStartupFile(path string) startupFile { return startupFile{path: path} }
