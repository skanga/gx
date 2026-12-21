//go:build !windows && !darwin

package profile

// WorkspaceKey returns the saved key for a workspace directory.
func WorkspaceKey[V any](_ map[string]V, path string) string { return path }
