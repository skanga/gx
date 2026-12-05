package session

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"gx/internal/filelock"
)

type OrphanSweep struct{ Removable, Removed, Kept int }

var sideID = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,255}$`)

// SweepOrphans inspects session-files and terminal in the selected profile.
// An unreadable catalog cannot establish that a session has disappeared.
func SweepOrphans(ctx context.Context, profile string, remove bool) (OrphanSweep, error) {
	var report OrphanSweep
	root, err := filepath.Abs(profile)
	if err != nil {
		return report, err
	}
	// Most gx profiles have no side folders. Do not create any during inspection.
	var roots []string
	for _, name := range []string{"session-files", "terminal"} {
		path := filepath.Join(root, name)
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			return report, err
		}
		roots = append(roots, name)
	}
	if len(roots) == 0 {
		return report, nil
	}
	home, _ := os.UserHomeDir()
	rootInfo, err := os.Stat(root)
	if err != nil {
		return report, err
	}
	homeInfo, _ := os.Stat(home)
	if filepath.Dir(root) == root || os.SameFile(rootInfo, homeInfo) {
		return report, errors.New("session side folders require a dedicated profile directory")
	}
	profileDir, err := openSweepDir(root)
	if err != nil {
		return report, err
	}
	defer profileDir.Close()
	var owners map[string]bool
	cutoff := time.Now().Add(-24 * time.Hour)
	for _, name := range roots {
		dir, err := openSweepChild(profileDir, name)
		if err != nil {
			return report, err
		}
		err = sweepSideRoot(ctx, profileDir, dir, cutoff, remove, &report, &owners)
		dir.Close()
		if err != nil {
			return report, err
		}
	}
	return report, nil
}

func sweepSideRoot(ctx context.Context, root, dir *os.File, cutoff time.Time, remove bool, report *OrphanSweep, owners *map[string]bool) error {
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		id := entry.Name()
		if !entry.IsDir() || !sideID.MatchString(id) || id == "." || id == ".." || strings.EqualFold(id, "v2") {
			continue
		}
		info, err := entry.Info()
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			report.Kept++
			continue
		}
		if info.ModTime().After(cutoff) {
			continue
		}
		if *owners == nil {
			*owners = make(map[string]bool)
			if err := indexSessionOwners(ctx, root, *owners); err != nil {
				return err
			}
		}
		if (*owners)[strings.ToLower(id)] {
			continue
		}
		if !remove {
			report.Removable++
			continue
		}
		if err := removeSideDir(ctx, dir, id, info); errors.Is(err, os.ErrNotExist) {
			continue
		} else if err != nil {
			report.Kept++
			continue
		}
		report.Removed++
	}
	return nil
}

func indexSessionOwners(ctx context.Context, root *os.File, kept map[string]bool) error {
	base, err := openSweepChild(root, "sessions")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer base.Close()
	entries, err := base.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		name := e.Name()
		kept[strings.ToLower(name)] = true // Includes earlier fx session directories.
		v2 := strings.EqualFold(name, "v2")
		if !v2 {
			if len(name) != 64 {
				continue
			}
			if _, err := hex.DecodeString(name); err != nil {
				continue
			}
		}
		dir, err := openSweepChild(base, name)
		if err != nil {
			return err
		}
		children, err := dir.ReadDir(-1)
		dir.Close()
		if err != nil {
			return err
		}
		for _, child := range children {
			if v2 {
				kept[strings.ToLower(child.Name())] = true
				continue
			}
			id, ext, ok := strings.Cut(child.Name(), ".")
			if !ok || !validID(id) {
				continue
			}
			switch ext {
			case "json":
				kept[strings.ToLower(id)] = true // Includes damaged snapshots.
			case "lock":
				// An open session has a writer lock before its first saved turn.
				if !child.Type().IsRegular() {
					kept[strings.ToLower(id)] = true
					continue
				}
				held, err := filelock.Held(filepath.Join(dir.Name(), child.Name()))
				if held || err != nil {
					kept[strings.ToLower(id)] = true
				}
			}
		}
	}
	return nil
}

func unsafeSweepDir(path string) error {
	return fmt.Errorf("session cleanup needs a private directory at %s", path)
}
