package capture

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"hash/fnv"
	"io"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gx/internal/safepath"
)

type storeUsage struct {
	bytes       uint64
	measured    int64
	fingerprint uint64
}

func fingerprint(base string, now time.Time) uint64 {
	// Temporary staging bytes must be remeasured after a capture removes them.
	// LFS clean filters store content outside the Git object database. A
	// change there is invisible to Git object directory timestamps.
	if _, err := os.Lstat(filepath.Join(base, "store.git", "lfs")); !os.IsNotExist(err) {
		return 0
	}
	if _, err := os.Lstat(filepath.Join(base, conversionScratch)); !os.IsNotExist(err) {
		return 0
	}
	objects := filepath.Join(base, "store.git", "objects")
	dir, err := safepath.Open(objects, true)
	if err != nil {
		return 0
	}
	defer dir.Close()
	info, err := dir.Stat()
	if err != nil {
		return 0
	}
	h := fnv.New64a()
	cutoff := now.Add(-2 * time.Second)
	add := func(name string, mtime time.Time) bool {
		if !mtime.Before(cutoff) {
			return false
		}
		h.Write([]byte(name))
		var b [8]byte
		binary.LittleEndian.PutUint64(b[:], uint64(mtime.UnixNano()))
		h.Write(b[:])
		return true
	}
	if !add("", info.ModTime()) {
		return 0
	}
	// os.ReadDir supplies stable ordering across processes.
	entries, err := os.ReadDir(objects)
	if err != nil {
		return 0
	}
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil || !add(e.Name(), info.ModTime()) {
			return 0
		}
	}
	// Windows can return an old directory timestamp just after a pack
	// appears. Include the pack files themselves in the cache key.
	packs, err := os.ReadDir(filepath.Join(objects, "pack"))
	if err != nil && !os.IsNotExist(err) {
		return 0
	}
	for _, p := range packs {
		info, err := p.Info()
		if err != nil || !info.Mode().IsRegular() || !add("pack/"+p.Name(), info.ModTime()) {
			return 0
		}
		var size [8]byte
		binary.LittleEndian.PutUint64(size[:], uint64(info.Size()))
		h.Write(size[:])
	}
	return h.Sum64()
}

func readUsage(path string, now time.Time) map[string]storeUsage {
	f, err := safepath.Open(path, false)
	if err != nil {
		return nil
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, (1<<20)+1))
	if err != nil || len(raw) > 1<<20 || len(raw) == 0 || raw[len(raw)-1] != '\n' {
		return nil
	}
	lines := strings.Split(string(raw[:len(raw)-1]), "\n")
	header := strings.Fields(lines[0])
	if len(header) != 3 || header[0] != "v2" {
		return nil
	}
	remaining, err := strconv.ParseUint(header[1], 10, 64)
	if err != nil {
		return nil
	}
	latest := now.Add(24 * time.Hour).UnixMilli()
	validTime := func(txt string) (int64, bool) {
		t, err := strconv.ParseInt(txt, 10, 64)
		return t, err == nil && t >= 0 && t <= latest
	}
	if _, ok := validTime(header[2]); !ok {
		return nil
	}
	stores := map[string]storeUsage{}
	last := ""
	for _, line := range lines[1:] {
		f := strings.Fields(line)
		if len(f) != 4 || !validCaptureKey(f[0]) || f[0] <= last || len(f[3]) != 16 {
			return nil
		}
		size, err := strconv.ParseUint(f[1], 10, 64)
		if err != nil || size > remaining {
			return nil
		}
		remaining -= size
		t, ok := validTime(f[2])
		if !ok {
			return nil
		}
		hash, err := strconv.ParseUint(f[3], 16, 64)
		if err != nil {
			return nil
		}
		stores[f[0]] = storeUsage{size, t, hash}
		last = f[0]
	}
	return stores
}

func writeUsage(root string, data []byte) {
	f, err := os.CreateTemp(root, "usage.tmp-")
	if err != nil {
		return
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	closeErr := f.Close()
	if err == nil && closeErr == nil {
		_ = os.Rename(f.Name(), filepath.Join(root, "usage"))
	}
}

// Measure regular files only. A loose object is objects/xx/<hex suffix>;
// counting during the walk avoids visiting the same store twice.
func measureDir(ctx context.Context, dir string) (uint64, int, error) {
	var total uint64
	loose := 0
	obj := filepath.Join(dir, "store.git", "objects")
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			return err
		}
		total = addBytes(total, roundedBytes(info))
		parent := filepath.Dir(path)
		if len(filepath.Base(parent)) == 2 && filepath.Dir(parent) == obj {
			loose++
		}
		return nil
	})
	return total, loose, err
}

func roundedBytes(info fs.FileInfo) uint64 { return (uint64(info.Size()) + 4095) &^ uint64(4095) }
func addBytes(a, b uint64) uint64 {
	if math.MaxUint64-a < b {
		return math.MaxUint64
	}
	return a + b
}

func measureProfile(ctx context.Context, root string) (uint64, bool, error) {
	info, err := os.Lstat(root)
	if os.IsNotExist(err) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	if !info.IsDir() {
		return 0, false, fs.ErrInvalid
	}
	now := time.Now()
	cached := readUsage(filepath.Join(root, "usage"), now)
	dirs, err := os.ReadDir(root)
	if err != nil {
		return 0, false, err
	}
	var total uint64
	pack, changed := false, false
	var rows bytes.Buffer
	count := 0
	for _, d := range dirs {
		if err := ctx.Err(); err != nil {
			return 0, false, err
		}
		path := filepath.Join(root, d.Name())
		if !d.IsDir() {
			if d.Type().IsRegular() {
				i, err := d.Info()
				if os.IsNotExist(err) {
					continue
				}
				if err != nil {
					return 0, false, err
				}
				total = addBytes(total, roundedBytes(i))
			}
			continue
		}
		isStore := validCaptureKey(d.Name())
		var hash uint64
		if isStore {
			hash = fingerprint(path, now)
		}
		u, ok := cached[d.Name()]
		age := now.UnixMilli() - u.measured
		if !ok || hash == 0 || u.fingerprint != hash || age < 0 || age >= int64(10*time.Minute/time.Millisecond) {
			size, loose, err := measureDir(ctx, path)
			if err != nil {
				return 0, false, err
			}
			u = storeUsage{size, now.UnixMilli(), hash}
			pack = pack || isStore && loose >= 1024
			changed = changed || isStore
		}
		total = addBytes(total, u.bytes)
		if isStore {
			fmt.Fprintf(&rows, "%s %d %d %016x\n", d.Name(), u.bytes, u.measured, u.fingerprint)
			count++
		}
	}
	if changed || count != len(cached) {
		var data bytes.Buffer
		var last int64
		if info, err := os.Lstat(filepath.Join(root, "last-maintenance")); err == nil && info.Mode().IsRegular() {
			last = info.ModTime().UnixMilli()
		}
		fmt.Fprintf(&data, "v2 %d %d\n", total, last)
		data.Write(rows.Bytes())
		if data.Len() <= 1<<20 {
			writeUsage(root, data.Bytes())
		}
	}
	return total, pack, nil
}
