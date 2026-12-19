package session

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"gx/internal/attachment"
	"gx/internal/filelock"
	"gx/internal/jsonwire"
	"gx/internal/safepath"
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
		if entry.IsDir() && (name == "images" || name == "tool-results" || name == "terminal" || name == "client" || name == "logs" || name == "subagent") {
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
func (source legacyCleanupSource) savedSideFiles(dir, profile, parent string, state *snapshot) bool {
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
	_, hasRegistry := source.sideFiles["subagent/children.json"]
	if hasRegistry {
		children, err := readLegacyChildren(filepath.Join(dir, "subagent"), filepath.Base(dir))
		if err != nil {
			return false
		}
		for _, c := range children {
			if c.Persistent == nil || state.Children[c.Persistent.Agent] != c.ID {
				return false
			}
		}
		delete(source.sideFiles, "subagent/children.json")
	}
	if _, ok := source.sideFiles["subagent/relationship-index.bin"]; ok {
		sub := filepath.Join(dir, "subagent")
		ids, err := indexedLegacyChildren(sub, filepath.Base(dir))
		if err != nil {
			return false
		}
		if !hasRegistry {
			saved := state.LegacyIndexedChildren
			for _, c := range ids {
				if len(saved) > 0 && saved[0] == c.ID {
					saved = saved[1:]
					continue
				}
				if _, err := os.Lstat(filepath.Join(filepath.Dir(dir), c.ID)); !errors.Is(err, os.ErrNotExist) {
					return false
				}
			}
			if len(saved) != 0 {
				return false
			}
		}
		raw, err := relationshipFile(sub, "relationship-index.bin", 1024)
		if err != nil {
			return false
		}
		h, err := decodeRelationshipHeader(raw)
		if err != nil {
			return false
		}
		delete(source.sideFiles, "subagent/relationship-index.bin")
		for page := uint64(0); h.high != 0 && page <= (h.high-1)/64; page++ {
			delete(source.sideFiles, "subagent/"+relationshipPageName(page))
		}
	}
	if sum, ok := source.sideFiles["subagent/children.lock"]; ok && sum == sha256.Sum256(nil) {
		delete(source.sideFiles, "subagent/children.lock")
	}
	if sum, ok := source.sideFiles["subagent/owner.json"]; ok && parent != "" {
		f, err := openSnapshotFile(filepath.Join(dir, "subagent", "owner.json"))
		if err != nil {
			return false
		}
		raw, err := io.ReadAll(io.LimitReader(f, 512<<10))
		f.Close()
		var fields map[string]json.RawMessage
		var version int
		var owner string
		if err != nil || sha256.Sum256(raw) != sum || !jsonwire.ValidWithinDepth(string(raw), 2) || json.Unmarshal(raw, &fields) != nil || len(fields) != 2 || json.Unmarshal(fields["schema_version"], &version) != nil || version != 1 || json.Unmarshal(fields["parent_id"], &owner) != nil || owner != parent {
			return false
		}
		delete(source.sideFiles, "subagent/owner.json")
	}
	const prompt = "client/system-prompt.txt"
	if original, ok := source.sideFiles[prompt]; ok {
		if text, err := decodeClientPrompt(state.ClientPrompt); err == nil && sha256.Sum256([]byte(text)) == original {
			delete(source.sideFiles, prompt)
		}
	}
	const identities = "client/mcp-tool-identities.json"
	if original, ok := source.sideFiles[identities]; ok && savedLegacyToolIdentities(filepath.Join(dir, filepath.FromSlash(identities)), original, state.ToolIdentities) {
		delete(source.sideFiles, identities)
	}
	for _, msg := range state.Messages {
		pack := "tool-results/" + msg.ToolImageHandle
		if original, ok := source.sideFiles[pack]; ok && savedLegacyImagePack(profile, filepath.Base(dir), msg.ToolImageHandle, original) {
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
		if original, ok := source.sideFiles[replay]; ok && savedLegacyReplay(profile, r.ReplayFile, original) {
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
			if original, ok := source.sideFiles[path]; ok && savedLegacyReplay(profile, filename, original) {
				delete(source.sideFiles, path)
			}
		}
	}
	if len(source.terminalDirs) > 0 {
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
func cleanLegacyRoot(dir, profile, parent, fingerprint string, state *snapshot) {
	if fingerprint == "" {
		return
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || (runtime.GOOS != "windows" && info.Mode().Perm()&0022 != 0) {
		return
	}
	path := filepath.Join(dir, "session.lock")
	// Capture the file ID from an open handle. Windows Lstat defers that
	// lookup until SameFile, when an exclusive lease can prevent reopening.
	original, err := safepath.Open(path, false)
	if err != nil {
		return
	}
	before, err := original.Stat()
	original.Close()
	if err != nil {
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
	defer os.Remove(stage)
	leasePath := path
	if runtime.GOOS == "windows" {
		// Windows refuses to move a directory with open descendants. Acquire
		// the same file's byte-range lock through a link outside the source.
		leasePath = filepath.Join(stage, "lease")
		if err := os.Link(path, leasePath); err != nil {
			return
		}
		defer os.Remove(leasePath)
	}
	lock, err := filelock.Try(leasePath)
	if err != nil {
		return
	}
	defer lock.Close()
	held, err := lock.Stat()
	if err != nil || !os.SameFile(before, held) {
		return
	}
	source := inspectLegacyCleanupSource(dir)
	if source.fingerprint != fingerprint || !source.savedSideFiles(dir, profile, parent, state) {
		return
	}
	current, err := os.Lstat(dir)
	if err != nil || !os.SameFile(info, current) {
		return
	}
	dest := filepath.Join(stage, filepath.Base(dir))
	if err := os.Rename(dir, dest); err != nil {
		return
	}
	if filelock.SyncDir(base) != nil || filelock.SyncDir(stage) != nil {
		return
	}
	os.RemoveAll(dest)
}

func legacySnapshotFromBuckets(buckets []string, id string) (snapshot, error) {
	for _, bucket := range buckets {
		f, err := openSnapshotFile(filepath.Join(bucket, id+".json"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return snapshot{}, err
		}
		state, err := decodeSnapshot(f, id)
		f.Close()
		return state, err
	}
	return snapshot{}, os.ErrNotExist
}

// Each converted member can be cleaned once its native copy is published.
// A child lives in its parent's private profile, including its side files.
func cleanLegacyFamily(source, profile, parent string, state *snapshot, depth int) {
	if depth > maxChildDepth {
		return
	}
	id := filepath.Base(source)
	if len(state.Children)+len(state.LegacyIndexedChildren) > 0 {
		agents, err := childProfile(profile, id, false)
		if err != nil {
			return
		}
		base, err := sessionCatalogDir(agents)
		if err != nil {
			return
		}
		buckets, err := catalogBuckets(base)
		if err != nil {
			return
		}
		complete := true
		for _, child := range legacyFamilyIDs(state) {
			if !validID(child) || child == id {
				return
			}
			saved, err := legacySnapshotFromBuckets(buckets, child)
			if err != nil || saved.ChildWork == nil {
				complete = false
				continue
			}
			cleanLegacyFamily(filepath.Join(filepath.Dir(source), child), agents, id, &saved, depth+1)
		}
		if !complete {
			return
		}
	}
	cleanLegacyRoot(source, profile, parent, state.LegacyCleanupFingerprint, state)
}

func legacyFamilyIDs(state *snapshot) []string {
	ids := append([]string(nil), state.LegacyIndexedChildren...)
	for _, child := range state.Children {
		ids = append(ids, child)
	}
	return ids
}
