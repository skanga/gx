package runner

import (
	"errors"
	"os"
)

// A browser cannot pin filesystem entries for an external runner.
func consentDir(*os.File, string) (*os.File, error)               { return nil, errors.ErrUnsupported }
func replaceRecord(*os.File, string, []byte) error                { return errors.ErrUnsupported }
func tryRunnerLock(*os.File, string) (*os.File, error)            { return nil, errors.ErrUnsupported }
func removeStateEntry(*os.File, string) error                     { return errors.ErrUnsupported }
func removeStateFile(*os.File, string) error                      { return errors.ErrUnsupported }
func syncLink(string) (string, error)                             { return "", errors.ErrUnsupported }
func newBackTemp(*os.File, string, os.FileMode) (*os.File, error) { return nil, errors.ErrUnsupported }
func installBackTemp(*os.File, string, string, bool) error        { return errors.ErrUnsupported }
