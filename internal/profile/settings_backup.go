package profile

import (
	"bytes"
	"cmp"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"time"

	"gx/internal/filelock"
	"gx/internal/safepath"
)

func settingsBackupDir(storage string) (string, error) {
	root, err := filepath.EvalSymlinks(storage)
	if err != nil {
		return "", err
	}
	root, err = filepath.Abs(root)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(root, "backups")
	if err := os.Mkdir(dir, 0700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	f, err := safepath.Open(dir, true)
	if err != nil {
		return "", err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", err
	}
	if runtime.GOOS != "windows" && info.Mode().Perm() != 0700 {
		if err := f.Chmod(0700); err != nil {
			return "", err
		}
	}
	return dir, nil
}

var settingsCopyName = regexp.MustCompile(`^settings\.json\.(backup|corrupt)\.([0-9]+)(?:-([0-9a-fA-F]{16})-[0-9a-fA-F]{32})?$`)

type settingsCopy struct {
	name      string
	sequence  uint64
	timestamp int64
}

// Called under the settings writer lock. Sequence numbers keep copies ordered
// when the clock moves backwards and are shared with fx's corrupt-file copies.
func copySettings(storage, kind string, original []byte, keep int) error {
	dir, err := settingsBackupDir(storage)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	var latest uint64
	var copies []settingsCopy
	for _, e := range entries {
		parts := settingsCopyName.FindStringSubmatch(e.Name())
		if parts == nil {
			continue
		}
		seq, _ := strconv.ParseUint(parts[3], 16, 64)
		latest = max(latest, seq)
		stamp, err := strconv.ParseInt(parts[2], 10, 64)
		if err == nil && parts[1] == kind && e.Type().IsRegular() {
			if kind == "corrupt" && matchesSettingsCopy(filepath.Join(dir, e.Name()), original) {
				return nil
			}
			copies = append(copies, settingsCopy{e.Name(), seq, stamp})
		}
	}
	if latest == ^uint64(0) {
		return errors.New("settings backup sequence exhausted")
	}
	var suffix [16]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		return err
	}
	name := fmt.Sprintf("settings.json.%s.%d-%016x-%x", kind, time.Now().UnixMilli(), latest+1, suffix)
	if err := replaceFile(filepath.Join(dir, name), original); err != nil {
		return err
	}
	// The new copy already occupies one of the retained slots.
	if len(copies) < keep {
		return nil
	}
	slices.SortFunc(copies, func(a, b settingsCopy) int {
		return cmp.Or(cmp.Compare(b.sequence, a.sequence), cmp.Compare(b.timestamp, a.timestamp), cmp.Compare(b.name, a.name))
	})
	for _, old := range copies[keep-1:] {
		path := filepath.Join(dir, old.name)
		f, err := safepath.OpenSessionFile(path)
		if err != nil {
			continue
		}
		f.Close()
		if err := os.Remove(path); err != nil {
			return err
		}
	}
	return filelock.SyncDir(dir)
}

func matchesSettingsCopy(path string, original []byte) bool {
	f, err := safepath.OpenSessionFile(path)
	if err != nil {
		return false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, int64(len(original))+1))
	return err == nil && bytes.Equal(data, original)
}
