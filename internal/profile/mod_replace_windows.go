package profile

import "gx/internal/filelock"

func replaceModLink(source, target string) error { return filelock.ReplacePath(source, target) }
