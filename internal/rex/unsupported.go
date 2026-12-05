//go:build !linux && !darwin

package rex

import "context"

func Install(context.Context, string, string, string) bool { return false }

func StartRenamer(workspace string) *Renamer { return nil }
