package workspace

import "gx/internal/safepath"

func profilePathSpelling(path string) string { return safepath.SystemPath(path) }
