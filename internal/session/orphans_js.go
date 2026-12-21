package session

import (
	"context"
	"errors"
	"os"
)

// The JavaScript filesystem cannot pin a directory while removing its children.
var errSweepUnsupported = errors.New("session orphan cleanup is unavailable on JavaScript hosts")

func openSweepDir(string) (*os.File, error)                              { return nil, errSweepUnsupported }
func openSweepChild(*os.File, string) (*os.File, error)                  { return nil, errSweepUnsupported }
func removeSideDir(context.Context, *os.File, string, os.FileInfo) error { return errSweepUnsupported }
