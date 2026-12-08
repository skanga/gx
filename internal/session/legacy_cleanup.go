package session

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"runtime"

	"gx/internal/filelock"
)

// For a v1 root with only metadata and an event log, the importer reads all
// durable content into its snapshot. Other layouts need per-file evidence
// before cleanup can take their original files.
func legacyCleanupFingerprint(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return ""
	}
	hash := sha256.New()
	for _, e := range entries {
		if !e.Type().IsRegular() {
			return ""
		}
		name := e.Name()
		switch name {
		case "session.lock", "owner.live", "history-cache.bin":
			continue
		case "session.json", "permissions.json", "events.jsonl":
		default:
			return ""
		}
		f, err := openSnapshotFile(filepath.Join(dir, name))
		if err != nil {
			return ""
		}
		io.WriteString(hash, name)
		hash.Write([]byte{0})
		size, err := io.Copy(hash, f)
		f.Close()
		if err != nil {
			return ""
		}
		var length [8]byte
		binary.LittleEndian.PutUint64(length[:], uint64(size))
		hash.Write(length[:])
	}
	return hex.EncodeToString(hash.Sum(nil))
}

// Cleanup is best effort after durable publication. Detach the entire
// directory under the source lease before unlinking its files.
func cleanLegacyRoot(dir, fingerprint string) {
	if len(fingerprint) != sha256.Size*2 {
		return
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || (runtime.GOOS != "windows" && info.Mode().Perm()&0022 != 0) {
		return
	}
	path := filepath.Join(dir, "session.lock")
	before, err := os.Lstat(path)
	if err != nil || !before.Mode().IsRegular() {
		return
	}
	lock, err := filelock.Try(path)
	if err != nil {
		return
	}
	defer lock.Close()
	held, err := lock.Stat()
	if err != nil || !os.SameFile(before, held) || legacyCleanupFingerprint(dir) != fingerprint {
		return
	}
	current, err := os.Lstat(dir)
	if err != nil || !os.SameFile(info, current) {
		return
	}
	base := filepath.Dir(dir)
	trash, err := ensureFilesDir(filepath.Join(base, "trash+v1"))
	if err != nil {
		return
	}
	trashInfo, err := os.Lstat(trash)
	if err != nil || !trashInfo.IsDir() || (runtime.GOOS != "windows" && trashInfo.Mode().Perm()&0077 != 0) {
		return
	}
	stage, err := os.MkdirTemp(trash, "gx-")
	if err != nil {
		return
	}
	dest := filepath.Join(stage, filepath.Base(dir))
	if err := os.Rename(dir, dest); err != nil {
		os.Remove(stage)
		return
	}
	if filelock.SyncDir(base) != nil || filelock.SyncDir(stage) != nil {
		return
	}
	os.RemoveAll(stage)
}
