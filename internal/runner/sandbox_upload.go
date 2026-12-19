package runner

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"gx/internal/safepath"
)

type syncReport struct {
	ManifestReset, JournalSetAside bool
	PendingCleared                 int
	SizeNote                       string
	Recovered                      bool
	Missing                        []string
	Complete                       bool
	Sent, Deleted                  int
}

func nulList(paths []string) string {
	if len(paths) == 0 {
		return ""
	}
	return strings.Join(paths, "\x00") + "\x00"
}

// uploadWorkspace holds the repository lock through the final archive reply and
// manifest replacement. A failed or interrupted transfer is retried from the
// last acknowledged generation.
func (s persistentSandbox) uploadWorkspace(ctx context.Context, root, runID string, include, bringBack []string) (sandboxSession, syncReport, error) {
	var report syncReport
	if !lowerHex(runID, 16) {
		return sandboxSession{}, report, errors.New("invalid run ID")
	}
	state, err := s.withWorkspace(ctx, root, &report, func(session sandboxSession, gen string) error {
		raw, err := readBounded(filepath.Join(s.dir.Name(), "manifest.json"), 64<<20)
		if err != nil {
			return err
		}
		known, ok := decodeGeneration(raw)
		if !ok || gen != known {
			return errors.New("the workspace generation changed")
		}
		var manifest map[string]json.RawMessage
		if err = json.Unmarshal(raw, &manifest); err != nil {
			return err
		}
		var prior map[string]syncRecord
		if files := manifest["files"]; files != nil {
			if err = json.Unmarshal(files, &prior); err != nil {
				return err
			}
		}
		listing, err := listSyncFiles(ctx, root, include)
		if err != nil {
			return err
		}
		report.Missing, report.Complete = listing.missing, listing.complete
		plan, err := planSync(ctx, root, listing, prior)
		if err != nil {
			return err
		}
		meta := map[string]string{}
		if !listing.excludesUnavailable {
			updateSyncMetadata(manifest, meta, "excludes", ".git/info/exclude", listing.excludes)
		}
		if len(plan.removed) > 0 {
			meta[".git/fx-delete-"+runID] = nulList(plan.removed)
		}
		if len(plan.removed) > 0 || len(plan.next) != len(prior) {
			meta[".git/fx-pushed"] = nulList(slices.Sorted(maps.Keys(plan.next)))
		}
		if len(plan.changed) > 0 {
			var nonce [16]byte
			if _, err := rand.Read(nonce[:]); err != nil {
				return err
			}
			gen = hex.EncodeToString(nonce[:])
			meta[".git/fx-generation"] = gen
			manifest["generation"], _ = json.Marshal(gen)
		}
		for _, path := range bringBack {
			if !validSyncName(path) {
				return errors.New("unsafe bring-back path")
			}
		}
		updateSyncMetadata(manifest, meta, "bring_back_roots", ".git/fx-bring-back", nulList(bringBack))
		var pending []string
		if b := manifest["pending_back"]; b != nil {
			if err := json.Unmarshal(b, &pending); err != nil {
				return err
			}
		}
		for _, path := range pending {
			if !validSyncName(path) {
				return errors.New("unsafe pending path")
			}
		}
		updateSyncMetadata(manifest, meta, "pending_sha", ".git/fx-pending-back", nulList(pending))
		if len(plan.changed) > 0 && (len(pending) > 0 || pendingOnDisk(s.dir)) {
			var names []string
			for _, e := range plan.changed {
				names = append(names, e.name)
			}
			meta[".git/fx-sent-"+runID] = nulList(names)
		}
		if len(meta) == 0 && len(plan.changed) == 0 {
			return nil
		}
		if len(plan.next) > 100000 {
			return errors.New("sync record exceeds 100000 files")
		}
		manifest["files"], err = json.Marshal(plan.next)
		if err != nil {
			return err
		}
		next, err := json.Marshal(manifest)
		if err != nil {
			return err
		}
		if len(next) > 64<<20 {
			return errors.New("sync record exceeds 64 MiB")
		}
		if err := s.uploadChunks(ctx, root, session.ID, plan.changed, meta); err != nil {
			return err
		}
		if err := replaceRecord(s.dir, "manifest.json", next); err != nil {
			return err
		}
		report.Sent = len(plan.changed)
		report.Deleted = len(plan.removed)
		return nil
	})
	return state, report, err
}

func (s persistentSandbox) uploadChunks(ctx context.Context, root, id string, changes []syncEntry, meta map[string]string) error {
	for first := 0; ; {
		last := first
		var size int64
		for last < len(changes) {
			n := changes[last].record.Size
			if last > first && size+n > 32<<20 {
				break
			}
			size += n
			last++
		}
		final := last == len(changes)
		var metadata map[string]string
		if final {
			metadata = meta
		}
		if err := s.uploadChunk(ctx, root, id, changes[first:last], metadata); err != nil {
			return err
		}
		if final {
			break
		}
		first = last
	}
	return nil
}

func pendingOnDisk(dir *os.File) bool {
	f, err := safepath.Open(filepath.Join(dir.Name(), "pending"), true)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	if err != nil {
		return true
	}
	defer f.Close()
	_, err = f.Readdirnames(1)
	return err != io.EOF
}

func updateSyncMetadata(manifest map[string]json.RawMessage, meta map[string]string, key, name, content string) {
	digest := fmt.Sprintf("%x", sha256.Sum256([]byte(content)))
	var previous string
	if b := manifest[key]; b != nil {
		_ = json.Unmarshal(b, &previous)
	}
	if previous != digest && !(previous == "" && content == "") {
		meta[name] = content
	}
	manifest[key], _ = json.Marshal(digest)
}

var errUploadFolderMissing = errors.New("the sandbox upload folder is missing")

func (s persistentSandbox) uploadChunk(ctx context.Context, root, session string, entries []syncEntry, metadata map[string]string) error {
	f, err := os.CreateTemp(s.dir.Name(), ".fx-chunk-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	if err := writeSyncArchive(ctx, f, root, entries, metadata); err != nil {
		return err
	}
	length, err := f.Seek(0, io.SeekCurrent)
	if err != nil {
		return err
	}
	if _, err = f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	headers := http.Header{"Content-Type": {"application/gzip"}, "X-Cwd": {sandboxPath(root)}}
	endpoint := "/v2/sandboxes/sessions/" + url.PathEscape(session) + "/fs/write?teamId=" + url.QueryEscape(s.team)
	timeout := 30*time.Second + time.Duration((length+(128<<10)-1)/(128<<10))*time.Second
	resp, err := s.login.sendRequest(ctx, http.MethodPost, endpoint, io.LimitReader(f, length), headers, length, timeout)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode == 400 {
		raw, err := io.ReadAll(io.LimitReader(resp.Body, (256<<10)+1))
		var problem struct{ Error struct{ Stderr string } }
		if err == nil && len(raw) <= 256<<10 && json.Unmarshal(raw, &problem) == nil && strings.Contains(problem.Error.Stderr, "Cannot open") {
			return errUploadFolderMissing
		}
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		if resp.StatusCode == 404 || resp.StatusCode == 410 || resp.StatusCode == 401 || resp.StatusCode == 403 {
			return &sandboxStatus{code: resp.StatusCode, detail: "the workspace upload was refused"}
		}
		return fmt.Errorf("sending files failed: HTTP %d", resp.StatusCode)
	}
	_, err = io.Copy(io.Discard, io.LimitReader(resp.Body, 256<<10))
	return err
}

func writeSyncArchive(ctx context.Context, w io.Writer, root string, entries []syncEntry, metadata map[string]string) error {
	gz := gzip.NewWriter(w)
	tw := tar.NewWriter(gz)
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return err
		}
		header, err := tar.FileInfoHeader(e.info, e.link)
		if err != nil {
			return err
		}
		header.Name = e.name
		header.Uid = 0
		header.Gid = 0
		header.Uname = ""
		header.Gname = ""
		if err := tw.WriteHeader(header); err != nil {
			return err
		}
		if header.Typeflag == tar.TypeSymlink {
			continue
		}
		f, err := safepath.Open(filepath.Join(root, filepath.FromSlash(e.name)), false)
		if err != nil {
			return err
		}
		h := sha256.New()
		n, err := io.Copy(io.MultiWriter(tw, h), ctxReader{ctx, f})
		f.Close()
		if err != nil {
			return err
		}
		if n != e.record.Size || fmt.Sprintf("%x", h.Sum(nil)) != e.record.Hash {
			return fmt.Errorf("file changed during upload: %q", e.name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(metadata)) {
		content := metadata[name]
		if err := tw.WriteHeader(&tar.Header{Name: name, Mode: 0644, Size: int64(len(content)), ModTime: time.Now()}); err != nil {
			return err
		}
		if _, err := io.WriteString(tw, content); err != nil {
			return err
		}
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gz.Close()
}
