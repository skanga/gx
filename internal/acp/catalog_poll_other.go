//go:build !linux && !darwin && !freebsd && !openbsd && !netbsd && !dragonfly

package acp

import "os"

// Without descriptor polling, inspect only already buffered frames.
func inputReady(input, wake *os.File) bool { return false }
