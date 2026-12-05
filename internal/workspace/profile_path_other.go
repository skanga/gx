//go:build !windows && !darwin

package workspace

func profilePathSpelling(path string) string { return path }
