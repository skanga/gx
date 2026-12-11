// Package testutil provides fixtures shared by gx tests.
package testutil

import (
	"path/filepath"
	"testing"
)

// Workspace returns a temporary directory as gx will record it in session metadata.
// Some systems put the temporary directory under an alias such as /var.
func Workspace(t *testing.T) string {
	t.Helper()
	path, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return path
}
