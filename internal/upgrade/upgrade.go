// Package upgrade installs verified gx release archives over the running executable.
package upgrade

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"time"

	"gx/internal/filelock"
)

type Build struct {
	Version  string
	Channel  string
	Revision string
	Number   uint32
}

type Result struct {
	Current Build
	Latest  Build
	Changed bool
}

const releaseAPI = "https://api.github.com/repos/skanga/gx/releases/latest"
const releases = "https://github.com/skanga/gx/releases/download/"
const maxArchive = 128 << 20

var revisionPattern = regexp.MustCompile("^[a-fA-F0-9]{7,64}$")

func versionParts(version string) ([3]uint32, bool) {
	var parts [3]uint32
	version = strings.TrimPrefix(version, "v")
	fields := strings.Split(version, ".")
	if len(fields) != 3 || len(version) > 32 {
		return parts, false
	}
	for i, f := range fields {
		n, err := strconv.ParseUint(f, 10, 32)
		if err != nil {
			return parts, false
		}
		parts[i] = uint32(n)
	}
	return parts, true
}

func newer(current, target Build) bool {
	if current.Channel != target.Channel {
		return true
	}
	if target.Channel == "dev" {
		if current.Number > 0 && target.Number > 0 {
			return target.Number > current.Number
		}
		n := min(len(current.Revision), len(target.Revision))
		return n < 7 || !strings.EqualFold(current.Revision[:n], target.Revision[:n])
	}
	a, _ := versionParts(current.Version)
	b, _ := versionParts(target.Version)
	return slices.Compare(b[:], a[:]) > 0
}

func fetch(ctx context.Context, client *http.Client, address string, limit int64, dest io.Writer) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept-Encoding", "identity")
	res, err := client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK || res.ContentLength > limit || (res.Header.Get("Content-Encoding") != "" && res.Header.Get("Content-Encoding") != "identity") {
		return fmt.Errorf("unexpected release response (HTTP %d)", res.StatusCode)
	}
	count, err := io.Copy(dest, io.LimitReader(res.Body, limit+1))
	if err != nil {
		return err
	}
	if count > limit || res.ContentLength >= 0 && count != res.ContentLength {
		return errors.New("invalid release response size")
	}
	return nil
}

func latest(ctx context.Context, client *http.Client, channel string) (Build, string, error) {
	var body bytes.Buffer
	var err error
	var tag string
	target := Build{Channel: channel}
	switch channel {
	case "stable":
		err = fetch(ctx, client, releaseAPI, 1<<20, &body)
		var meta struct {
			Tag string `json:"tag_name"`
		}
		if err == nil {
			err = json.Unmarshal(body.Bytes(), &meta)
		}
		target.Version, tag = strings.TrimPrefix(meta.Tag, "v"), meta.Tag
	case "dev":
		err = fetch(ctx, client, releases+"dev/latest.json", 4096, &body)
		var meta struct {
			Version string
			Commit  string
			Build   json.RawMessage
		}
		if err == nil {
			err = json.Unmarshal(body.Bytes(), &meta)
		}
		if !revisionPattern.MatchString(meta.Commit) {
			return Build{}, "", errors.New("invalid development revision")
		}
		target.Version, target.Revision = strings.TrimPrefix(meta.Version, "v"), meta.Commit
		_ = json.Unmarshal(meta.Build, &target.Number)
		tag = "dev-" + meta.Commit
	default:
		return Build{}, "", errors.New("unknown update channel")
	}
	if _, ok := versionParts(target.Version); err != nil || !ok || strings.HasPrefix(target.Version, "v") {
		return Build{}, "", errors.New("failed to fetch latest release version")
	}
	return target, tag, nil
}

// Run checks the published gx release and replaces the executable after checksum verification.
func Run(ctx context.Context, current Build, channel string) (Result, error) {
	u, err := installedUpdater()
	if err != nil {
		return Result{}, err
	}
	return u.run(ctx, current, channel)
}

type updater struct {
	client   *http.Client
	path     string
	identity os.FileInfo
}

func installedUpdater() (*updater, error) {
	path, err := os.Executable()
	if err != nil {
		return nil, err
	}
	path, err = filepath.EvalSymlinks(path)
	if err != nil {
		return nil, err
	}
	client := &http.Client{Timeout: 2 * time.Minute, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if len(via) >= 10 || req.URL.Scheme != "https" {
			return errors.New("invalid release redirect")
		}
		return nil
	}}
	return newUpdater(path, client)
}

func newUpdater(path string, client *http.Client) (*updater, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	return &updater{client: client, path: path, identity: info}, nil
}

func (u *updater) run(ctx context.Context, current Build, channel string) (Result, error) {
	path, client := u.path, u.client
	target, tag, err := latest(ctx, client, channel)
	if err != nil {
		return Result{}, err
	}
	result := Result{Current: current, Latest: target}
	if !newer(current, target) {
		return result, nil
	}
	lock, err := filelock.ForPath(ctx, path)
	if err != nil {
		return result, err
	}
	defer lock.Close()
	now, err := os.Stat(path)
	if err != nil || !os.SameFile(u.identity, now) {
		return result, errors.New("gx executable changed during upgrade")
	}
	name := "gx-" + runtime.GOOS + "-" + runtime.GOARCH + ".tar.gz"
	address := releases + tag + "/" + name
	var checksum bytes.Buffer
	if err := fetch(ctx, client, address+".sha256", 4096, &checksum); err != nil {
		return result, errors.New("failed to fetch release checksum")
	}
	fields := strings.Fields(checksum.String())
	if len(fields) < 1 || len(fields) > 2 || len(fields) == 2 && strings.TrimPrefix(fields[1], "*") != name {
		return result, errors.New("invalid release checksum")
	}
	want, err := hex.DecodeString(fields[0])
	if err != nil || len(want) != sha256.Size {
		return result, errors.New("invalid release checksum")
	}
	archive, err := os.CreateTemp("", "gx-release-*")
	if err != nil {
		return result, err
	}
	defer os.Remove(archive.Name())
	defer archive.Close()
	hash := sha256.New()
	if err := fetch(ctx, client, address, maxArchive, io.MultiWriter(archive, hash)); err != nil {
		return result, fmt.Errorf("download release archive: %w", err)
	}
	if !bytes.Equal(hash.Sum(nil), want) {
		return result, errors.New("downloaded archive failed integrity check")
	}
	if _, err := archive.Seek(0, io.SeekStart); err != nil {
		return result, err
	}
	if err := replaceExecutable(ctx, path, archive, now.Mode().Perm()); err != nil {
		return result, err
	}
	u.identity, err = os.Stat(path)
	if err != nil {
		return result, err
	}
	result.Changed = true
	return result, nil
}

func replaceExecutable(ctx context.Context, path string, archive io.Reader, mode os.FileMode) error {
	gz, err := gzip.NewReader(archive)
	if err != nil {
		return err
	}
	defer gz.Close()
	limited := &io.LimitedReader{R: gz, N: maxArchive + 1}
	tr := tar.NewReader(limited)
	entry := "gx"
	if runtime.GOOS == "windows" {
		entry += ".exe"
	}
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".gx-upgrade-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	defer f.Close()
	found := false
	var total int64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		if h.Size > maxArchive-total {
			return errors.New("expanded release archive exceeds limit")
		}
		total += h.Size
		if h.Name != entry && h.Name != "./"+entry {
			continue
		}
		if found || h.Typeflag != tar.TypeReg || h.Size <= 0 {
			return errors.New("invalid gx executable in release")
		}
		if _, err := io.CopyN(f, tr, h.Size); err != nil {
			return err
		}
		found = true
	}
	// Drain the gzip stream to check its trailer and count tar padding and headers.
	if _, err := io.Copy(io.Discard, limited); err != nil {
		return err
	}
	if limited.N == 0 {
		return errors.New("expanded release archive exceeds limit")
	}
	if !found {
		return errors.New("release archive has no gx executable")
	}
	if err := f.Chmod(mode); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := filelock.ReplacePath(f.Name(), path); err != nil {
		return err
	}
	return filelock.SyncDir(dir)
}
