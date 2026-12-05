// Package filelock provides process-scoped locks for persistent gx state.
package filelock

import "errors"

var ErrBusy = errors.New("file is locked by another gx process")
