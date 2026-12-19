//go:build !windows

package profile

import "os"

func replaceModLink(source, target string) error {
	return os.Rename(source, target)
}
