package session

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"gx/internal/attachment"
	"gx/internal/filelock"
)

// Flat roots use fx's metadata fingerprint. Native snapshots additionally
// bind the names and contents of imported side files.
type legacyCleanupSource struct {
	fingerprint  string
	sideFiles    map[string][sha256.Size]byte
	terminalDirs []string
}

func inspectLegacyCleanupSource(dir string) legacyCleanupSource {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return legacyCleanupSource{}
	}
	digest := sha256.New()
	var source legacyCleanupSource
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() && (name == "images" || name == "tool-results" || name == "terminal" || name == "client" || name == "logs") {
			if source.sideFiles == nil {
				source.sideFiles = make(map[string][sha256.Size]byte)
			}
			if !source.hashSideFiles(dir, name, digest, 0) {
				return legacyCleanupSource{}
			}
			continue
		}
		if !entry.Type().IsRegular() {
			return legacyCleanupSource{}
		}
		switch name {
		case "session.lock", "owner.live", "history-cache.bin":
			continue
		case "session.json", "permissions.json", "events.jsonl", "recovery.json":
		default:
			return legacyCleanupSource{}
		}
		f, err := openSnapshotFile(filepath.Join(dir, name))
		if err != nil {
			return legacyCleanupSource{}
		}
		io.WriteString(digest, name)
		digest.Write([]byte{0})
		n, err := io.Copy(digest, f)
		f.Close()
		if err != nil {
			return legacyCleanupSource{}
		}
		var size [8]byte
		binary.LittleEndian.PutUint64(size[:], uint64(n))
		digest.Write(size[:])
	}
	source.fingerprint = hex.EncodeToString(digest.Sum(nil))
	if source.sideFiles != nil {
		source.fingerprint = "gx-side-v1:" + source.fingerprint
	}
	return source
}

func (source *legacyCleanupSource) hashSideFiles(dir, folder string, digest hash.Hash, depth int) bool {
	terminal := folder == "terminal" || strings.HasPrefix(folder, "terminal/")
	if terminal {
		source.terminalDirs = append(source.terminalDirs, folder)
	}
	entries, err := os.ReadDir(filepath.Join(dir, folder))
	if err != nil {
		return false
	}
	io.WriteString(digest, folder+"/\x00")
	for _, entry := range entries {
		path := folder + "/" + entry.Name()
		if entry.IsDir() && (terminal || path == "logs/commands") {
			if depth+1 >= 8 || !source.hashSideFiles(dir, path, digest, depth+1) {
				return false
			}
			continue
		}
		if !entry.Type().IsRegular() {
			return false
		}
		f, err := openSnapshotFile(filepath.Join(dir, filepath.FromSlash(path)))
		if err != nil {
			return false
		}
		// Larger files cannot be present in an imported inline image or result.
		h := sha256.New()
		var data io.Reader = f
		limit := int64(attachment.MaxImageBytes)
		if folder == "logs/commands" {
			limit = 512 << 20
		}
		if !terminal {
			data = io.LimitReader(f, limit+1)
		}
		n, err := io.Copy(h, data)
		f.Close()
		if err != nil || (!terminal && n > limit) {
			return false
		}
		sum := [sha256.Size]byte(h.Sum(nil))
		source.sideFiles[path] = sum
		io.WriteString(digest, path+"\x00")
		digest.Write(sum[:])
	}
	return true
}

// A source can contain an unattached image or a result whose handle failed
// validation during replay. Verify each file against the published snapshot.
func (source legacyCleanupSource) savedSideFiles(dir string, state *snapshot) bool {
	if source.sideFiles == nil {
		return true
	}
	if state == nil {
		return false
	}
	for id, body := range fxArchiveRecords(*state) {
		name := "tool-results/compacted-" + id + ".txt"
		if original, ok := source.sideFiles[name]; ok && original == sha256.Sum256([]byte(body)) {
			delete(source.sideFiles, name)
		}
	}
	const prompt = "client/system-prompt.txt"
	if original, ok := source.sideFiles[prompt]; ok && sha256.Sum256([]byte(state.ClientPrompt)) == original {
		delete(source.sideFiles, prompt)
	}
	const identities = "client/mcp-tool-identities.json"
	if original, ok := source.sideFiles[identities]; ok && savedLegacyToolIdentities(filepath.Join(dir, filepath.FromSlash(identities)), original, state.ToolIdentities) {
		delete(source.sideFiles, identities)
	}
	for _, msg := range state.Messages {
		pack := "tool-results/" + msg.ToolImageHandle
		if original, ok := source.sideFiles[pack]; ok && savedLegacyImagePack(dir, msg.ToolImageHandle, original) {
			delete(source.sideFiles, pack)
		}
		for _, im := range msg.Images {
			if im.Base64 == "" {
				continue
			}
			h := sha256.New()
			_, err := io.Copy(h, base64.NewDecoder(base64.StdEncoding, strings.NewReader(im.Base64)))
			if err != nil {
				continue
			}
			sum := [sha256.Size]byte(h.Sum(nil))
			name := fmt.Sprintf("images/image-%d-%x.bin", im.ID, sum[:8])
			if original, ok := source.sideFiles[name]; ok && original == sum {
				delete(source.sideFiles, name)
			}
		}
	}
	for _, op := range state.Operations {
		r := op.Legacy
		if r == nil {
			continue
		}
		replay := "logs/commands/" + r.Replay
		if original, ok := source.sideFiles[replay]; ok && savedLegacyReplay(filepath.Dir(filepath.Dir(dir)), r.ReplayFile, original) {
			delete(source.sideFiles, replay)
		}
		if r.ResultMetadata == nil || !r.HasBody {
			continue
		}
		name := "tool-results/" + r.Handle
		if original, ok := source.sideFiles[name]; ok && original == sha256.Sum256([]byte(op.Result)) {
			delete(source.sideFiles, name)
		}
	}
	if out := state.RecoveredOutputs; out != nil {
		for handle, body := range out.Results {
			path := "tool-results/" + handle
			if original, ok := source.sideFiles[path]; ok && original == sha256.Sum256([]byte(body)) {
				delete(source.sideFiles, path)
			}
		}
		for handle, filename := range out.Replays {
			path := "logs/commands/" + handle
			if original, ok := source.sideFiles[path]; ok && savedLegacyReplay(filepath.Dir(filepath.Dir(dir)), filename, original) {
				delete(source.sideFiles, path)
			}
		}
	}
	if len(source.terminalDirs) > 0 {
		profile := filepath.Dir(filepath.Dir(dir))
		owner := filepath.Join(profile, "terminal", filepath.Base(dir))
		for _, parent := range []string{filepath.Dir(owner), owner} {
			if err := checkStoreDirectory(parent); err != nil {
				return false
			}
		}
		for _, name := range source.terminalDirs {
			info, err := os.Lstat(filepath.Join(owner, filepath.FromSlash(name)))
			if err != nil || !info.IsDir() {
				return false
			}
		}
		for name, original := range source.sideFiles {
			if !strings.HasPrefix(name, "terminal/") {
				continue
			}
			f, err := openSnapshotFile(filepath.Join(owner, filepath.FromSlash(name)))
			if err != nil {
				return false
			}
			h := sha256.New()
			_, err = io.Copy(h, f)
			f.Close()
			if err != nil || [sha256.Size]byte(h.Sum(nil)) != original {
				return false
			}
			delete(source.sideFiles, name)
		}
	}
	return len(source.sideFiles) == 0
}

// Cleanup is best effort after durable publication. Detach the entire
// directory under the source lease before unlinking its files.
func cleanLegacyRoot(dir, fingerprint string, state *snapshot) {
	if fingerprint == "" {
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
	if err != nil || !os.SameFile(before, held) {
		return
	}
	source := inspectLegacyCleanupSource(dir)
	if source.fingerprint != fingerprint || !source.savedSideFiles(dir, state) {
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
