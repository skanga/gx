//go:build !unix && !windows && !js

package safepath

import "os"

func linkCount(*os.File) (uint64, error) { return 0, os.ErrInvalid }
