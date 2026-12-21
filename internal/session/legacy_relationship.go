package session

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
)

// fx stores 64 variable-length slots per page. Only slots below the header's
// high watermark participate, but the entire page must decode successfully.
type relationshipHeader struct{ epoch, high uint64 }

func relationshipFile(dir, name string, limit int64) ([]byte, error) {
	f, err := openSnapshotFile(filepath.Join(dir, name))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(raw)) > limit {
		return nil, ErrInvalidSessionFormat
	}
	return raw, nil
}

func relationshipID(r *bytes.Reader) (string, error) {
	var n uint16
	if binary.Read(r, binary.LittleEndian, &n) != nil || n > 255 || int(n) > r.Len() {
		return "", ErrInvalidSessionFormat
	}
	b := make([]byte, n)
	_, err := io.ReadFull(r, b)
	return string(b), err
}

func validRelationshipID(id string) bool {
	return sessionIDPattern.MatchString(id) && id != "." && id != ".." && !strings.EqualFold(id, "v2")
}

func decodeRelationshipHeader(raw []byte) (relationshipHeader, error) {
	var h relationshipHeader
	if !bytes.HasPrefix(raw, []byte("FXRELH01")) {
		return h, ErrInvalidSessionFormat
	}
	r := bytes.NewReader(raw[8:])
	read := func(v any) bool { return binary.Read(r, binary.LittleEndian, v) == nil }
	var version uint32
	var generation, active, free, delivery, inode, size, offset uint64
	var mtime [16]byte
	if !read(&version) || version < 1 || version > 3 || version >= 2 && !read(&h.epoch) || !read(&generation) || !read(&h.high) || version == 3 && !read(&active) || !read(&free) || !read(&delivery) || !read(&inode) || !read(&size) || !read(&mtime) || !read(&offset) || active > h.high || delivery > h.high || offset > size {
		return h, ErrInvalidSessionFormat
	}
	var kind byte
	var slot, next uint64
	if !read(&kind) || kind > 2 || !read(&slot) || !read(&next) {
		return h, ErrInvalidSessionFormat
	}
	id, err := relationshipID(r)
	if err != nil || r.Len() != 0 {
		return h, ErrInvalidSessionFormat
	}
	if kind == 0 {
		if slot != math.MaxUint64 || next != math.MaxUint64 || id != "" {
			return h, ErrInvalidSessionFormat
		}
	} else if slot == math.MaxUint64 || !validRelationshipID(id) {
		return h, ErrInvalidSessionFormat
	}
	return h, nil
}

func relationshipPageName(page uint64) string {
	return fmt.Sprintf("relationship-page-%016x.bin", page)
}

func readRelationshipPage(raw []byte, h relationshipHeader, page uint64) ([]string, error) {
	if !bytes.HasPrefix(raw, []byte("FXRELP01")) {
		return nil, ErrInvalidSessionFormat
	}
	r := bytes.NewReader(raw[8:])
	read := func(v any) bool { return binary.Read(r, binary.LittleEndian, v) == nil }
	var version uint32
	var number, epoch uint64
	if !read(&version) || version < 1 || version > 2 || !read(&number) || number != page || version == 2 && !read(&epoch) || epoch != h.epoch {
		return nil, ErrInvalidSessionFormat
	}
	var ids []string
	for i := uint64(0); i < 64; i++ {
		var used byte
		var next uint64
		if !read(&used) || used > 1 || !read(&next) {
			return nil, ErrInvalidSessionFormat
		}
		id, err := relationshipID(r)
		if err != nil || used == 0 && id != "" || used == 1 && (next != math.MaxUint64 || !validRelationshipID(id)) {
			return nil, ErrInvalidSessionFormat
		}
		if used == 1 && i < h.high-page*64 {
			ids = append(ids, id)
		}
	}
	if r.Len() != 0 {
		return nil, ErrInvalidSessionFormat
	}
	return ids, nil
}

func indexedLegacyChildren(dir, parent string) ([]legacyChild, error) {
	raw, err := relationshipFile(dir, "relationship-index.bin", 1024)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	h, err := decodeRelationshipHeader(raw)
	if err != nil {
		return nil, err
	}
	seen := map[string]bool{}
	var children []legacyChild
	for page := uint64(0); h.high != 0 && page <= (h.high-1)/64; page++ {
		raw, err := relationshipFile(dir, relationshipPageName(page), 32<<10)
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("missing relationship page %d: %w", page, ErrInvalidSessionFormat)
		}
		if err != nil {
			return nil, fmt.Errorf("relationship page %d: %w", page, err)
		}
		ids, err := readRelationshipPage(raw, h, page)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			if id == parent || !validID(id) {
				return nil, ErrInvalidSessionFormat
			}
			if !seen[id] {
				seen[id] = true
				children = append(children, legacyChild{ID: id, indexed: true})
			}
		}
	}
	return children, nil
}
