package runner

import (
	"bytes"
	"encoding/json"
	"strings"

	"gx/internal/jsonwire"
)

// decodeGeneration validates the known manifest fields before trusting its
// marker. Older records can omit fields introduced by later runner versions.
func decodeGeneration(b []byte) (string, bool) {
	var fields map[string]json.RawMessage
	if !jsonwire.Valid(b) || json.Unmarshal(b, &fields) != nil || fields == nil {
		return "", false
	}
	var gen string
	for field, raw := range fields {
		switch field {
		case "generation", "excludes", "bring_back_roots", "pending_sha":
			var value string
			limit := 64
			if field == "generation" {
				limit = 128
			}
			if json.Unmarshal(raw, &value) != nil || value == "" || len(value) > limit {
				return "", false
			}
			if field == "generation" {
				gen = value
			}
		case "files", "brought":
			if !validManifestRecords(raw) {
				return "", false
			}
		case "spent_stamps", "pending_back", "skipped":
			var items []string
			if json.Unmarshal(raw, &items) != nil || items == nil {
				return "", false
			}
			count, size := 10000, 1024
			if field == "skipped" {
				count, size = 100000, 128
			}
			if len(items) > count {
				return "", false
			}
			for _, item := range items {
				if item == "" || len(item) > size {
					return "", false
				}
				if field == "spent_stamps" {
					id, ok := strings.CutPrefix(item, "fx-stamp-")
					if !ok || !lowerHex(id, 16) {
						return "", false
					}
				}
			}
		}
	}
	return gen, true
}

func validManifestRecords(raw json.RawMessage) bool {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if token, err := dec.Token(); err != nil || token != json.Delim('{') {
		return false
	}
	for count := 0; dec.More(); count++ {
		if count >= 100000 {
			return false
		}
		if _, err := dec.Token(); err != nil {
			return false
		}
		var r map[string]json.RawMessage
		if err := dec.Decode(&r); err != nil {
			return false
		}
		var size *uint64
		var mtime *int64
		var digest string
		if json.Unmarshal(r["size"], &size) != nil || size == nil || json.Unmarshal(r["mtime_ns"], &mtime) != nil || mtime == nil || json.Unmarshal(r["sha256"], &digest) != nil || len(digest) != 64 {
			return false
		}
	}
	token, err := dec.Token()
	return err == nil && token == json.Delim('}')
}
