//go:build unix

package hooks

import (
	"os"

	"golang.org/x/sys/unix"
)

func openLogAppend(path string) (*os.File, error) {
	return os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_APPEND|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0600)
}
