package session

import (
	"encoding/json"
	"regexp"
	"slices"
	"strconv"
)

// fx locates the body by reading this canonical prefix before decoding JSON.
var fxVerificationHeader = regexp.MustCompile(`^\{"v":([1-9][0-9]{0,9}),"seq":([1-9][0-9]{0,19}),"ts":(0|[1-9][0-9]{0,19}),"kind":"([a-z_]{1,32})"`)

func parseFXHeader(line []byte, expected uint64) (fxRecord, uint64, bool) {
	m := fxVerificationHeader.FindSubmatch(line)
	if m == nil {
		return fxRecord{}, 0, false
	}
	version, versionErr := strconv.ParseUint(string(m[1]), 10, 32)
	seq, seqErr := strconv.ParseUint(string(m[2]), 10, 64)
	ts, timeErr := strconv.ParseUint(string(m[3]), 10, 64)
	if versionErr != nil || seqErr != nil || seq != expected || timeErr != nil {
		return fxRecord{}, 0, false
	}
	return fxRecord{V: version, Seq: seq, Kind: string(m[4])}, ts, true
}

func knownFXEvent(kind string) bool {
	switch kind {
	case "session_created", "turn_started", "turn_committed", "turn_interrupted", "compacted",
		"item", "set", "child_spawned", "child_finished", "snapshot", "closed",
		"input_accepted", "input_delivered", "input_withdrawn":
		return true
	}
	return false
}

func parseFXVerificationRecord(line []byte, expected uint64) (fxRecord, bool) {
	r, _, ok := parseFXHeader(line, expected)
	if !ok {
		return fxRecord{}, false
	}
	if knownFXEvent(r.Kind) {
		var fields fxBodyFields
		if json.Unmarshal(line, &fields) != nil || !fields.verificationBody(&r) {
			return fxRecord{}, false
		}
	}
	return r, true
}

// The verifier reads only the fields owned by the event kind. In particular,
// future events may reuse field names with completely different wire types.
type fxBodyFields map[string]json.RawMessage

func (f fxBodyFields) required(key string, dest any) bool {
	raw := f[key]
	return raw != nil && string(raw) != "null" && json.Unmarshal(raw, dest) == nil
}

func (f fxBodyFields) optional(key string, dest any) bool {
	raw := f[key]
	return raw == nil || string(raw) == "null" || json.Unmarshal(raw, dest) == nil
}

func (f fxBodyFields) validImages() bool {
	var images []fxBodyFields
	if !f.optional("images", &images) {
		return false
	}
	for _, image := range images {
		var id uint64
		var field string
		if !image.required("id", &id) {
			return false
		}
		for _, key := range []string{"path", "media_type", "snapshot_path", "snapshot_sha256"} {
			if !image.required(key, &field) {
				return false
			}
		}
	}
	return true
}

func (f fxBodyFields) verificationBody(r *fxRecord) bool {
	switch r.Kind {
	case "session_created":
		var id string
		var origin fxBodyFields
		if !f.required("id", &id) || !f.required("workspace", &r.Workspace) ||
			!f.required("role", &r.Role) || (r.Role != "root" && r.Role != "child") ||
			!f.required("host", &r.Host) || !validFXHost(r.Host) ||
			!f.optional("parent", &r.Parent) || !f.optional("forked_from", &origin) {
			return false
		}
		if origin != nil {
			var seq uint64
			return origin.required("id", &id) && origin.required("seq", &seq) && f.required("forked_from", &r.ForkedFrom)
		}
	case "turn_started", "turn_committed":
		return f.required("turn", &r.Turn)
	case "turn_interrupted":
		return f.required("turn", &r.Turn) && f.required("reason", &r.Reason) && slices.Contains([]string{"cancel", "failed", "closed", "crash"}, r.Reason)
	case "compacted":
		return f["data"] != nil && f.optional("turn", &r.Turn)
	case "item":
		return f.required("turn", &r.Turn) && f.required("type", &r.Type) && f["data"] != nil && f.optional("blobs", &r.Blobs)
	case "set":
		r.Value = f["value"]
		return f.required("key", &r.Key) && f.optional("blobs", &r.Blobs)
	case "child_spawned", "child_finished":
		r.Data = f["data"]
		if !f.required("child", &r.Child) || !f.required("work_id", &r.WorkID) {
			return false
		}
		return r.Kind == "child_spawned" || (f.required("outcome", &r.Outcome) && slices.Contains([]string{"ok", "failed", "cancelled", "interrupted", "lost"}, r.Outcome))
	case "snapshot":
		r.State = f["state"]
		var offset uint64
		return f.required("covers_seq", &r.CoversSeq) && f.optional("compaction_offset", &offset)
	case "input_accepted", "input_delivered", "input_withdrawn":
		var id uint64
		if !f.required("id", &id) {
			return false
		}
		return r.Kind != "input_accepted" || (f.required("text", &r.Text) && f.optional("blobs", &r.Blobs) && f.validImages())
	}
	return true
}
