package session

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"strings"

	"gx/internal/jsonwire"
)

// fx stores UTF-8 file contents as strings and arbitrary bytes as arrays.
// A nil slice means the file was absent, while an empty slice is an empty file.
type fxDiffContent struct {
	Before []byte
	After  []byte
}

func fxSnapshotBytes(raw json.RawMessage) ([]byte, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	if raw[0] == '"' || raw[0] == '{' {
		var s jsonwire.DurableText
		err := json.Unmarshal(raw, &s)
		return []byte(s), err
	}
	if raw[0] != '[' || bytes.Contains(raw, []byte("null")) {
		return nil, errors.New("invalid fx snapshot bytes")
	}
	var b []byte
	err := json.Unmarshal(raw, &b)
	return b, err
}

var fxDiffHandle = regexp.MustCompile(`^diff-([0-9a-f]{16})-([0-9a-f]{16})\.json$`)

// Keep a verified copy with the imported operation so review still works
// after the source session is removed. A damaged optional pack leaves the preview.
func loadFXDiffContent(artifacts fxArtifacts, callID string, presentation json.RawMessage) *fxDiffContent {
	var p struct {
		Handle string `json:"content_handle"`
	}
	if len(presentation) == 0 || json.Unmarshal(presentation, &p) != nil {
		return nil
	}
	match := fxDiffHandle.FindStringSubmatch(p.Handle)
	call := sha256.Sum256([]byte(callID))
	if match == nil || match[1] != hex.EncodeToString(call[:8]) {
		return nil
	}
	path, expected, err := artifacts.locate("tool-results", p.Handle, match[2])
	if err != nil {
		return nil
	}
	f, err := openSnapshotFile(path)
	if err != nil {
		return nil
	}
	defer f.Close()
	const limit = 16 << 20
	info, err := f.Stat()
	if err != nil || info.Size() > limit {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(data) > limit {
		return nil
	}
	digest := sha256.Sum256(data)
	if !strings.HasPrefix(hex.EncodeToString(digest[:]), expected) || !jsonwire.Valid(data) {
		return nil
	}
	d := json.NewDecoder(bytes.NewReader(data))
	if open, _ := d.Token(); open != json.Delim('{') {
		return nil
	}
	var pack fxDiffContent
	fields := map[string]*[]byte{"previous_content": &pack.Before, "after_content": &pack.After}
	for d.More() {
		key, _ := d.Token()
		target := fields[key.(string)]
		var raw json.RawMessage
		if target == nil || d.Decode(&raw) != nil {
			return nil
		}
		delete(fields, key.(string))
		if *target, err = fxSnapshotBytes(raw); err != nil {
			return nil
		}
	}
	if pack.After == nil {
		return nil
	}
	return &pack
}
