package session

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"hash/crc32"
	"io"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

const fxFrameLimit = 4 << 20

var fxCRC = crc32.MakeTable(crc32.Castagnoli)

// A v2 line ends with the CRC32C of the JSON bytes preceding the crc field.
// An incomplete final append is invisible to readers.
func readFXFrames(f io.Reader, size int64, index bool, visit func([]byte) error) error {
	r := bufio.NewReader(io.LimitReader(f, size))
	var line []byte
	oversized := false
	for {
		fragment, err := r.ReadSlice('\n')
		if len(line)+len(fragment) > fxFrameLimit {
			oversized = true
		}
		if !oversized {
			line = append(line, fragment...)
		}
		if err == bufio.ErrBufferFull {
			continue
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if !oversized && validFXFrame(line) {
			if err := visit(line); err != nil {
				return err
			}
		} else if !index {
			return ErrInvalidSessionFormat
		}
		line = line[:0]
		oversized = false
	}
}

func validFXFrame(line []byte) bool {
	const marker = `,"crc":"`
	at := len(line) - len(marker) - 8 - 3
	if at < 1 || !bytes.HasPrefix(line[at:], []byte(marker)) || !bytes.HasSuffix(line, []byte("\"}\n")) {
		return false
	}
	checksum, err := strconv.ParseUint(string(line[at+len(marker):len(line)-3]), 16, 32)
	return err == nil && uint32(checksum) == crc32.Checksum(line[:at], fxCRC)
}

type fxCatalogEntry struct {
	ID, Op, Role, Host, Title, Language string
	Workspace                           *string
	Created, Updated, TS                *int64
	Turns                               *int
	Opened                              []int64
	Log                                 *int64
	Mtime                               *int64 `json:"log_mtime"`
}

func (e *fxCatalogEntry) validPut() bool {
	if e.Workspace == nil || len(e.Opened) != 5 || (e.Log == nil) != (e.Mtime == nil) {
		return false
	}
	for _, opened := range e.Opened {
		if opened < 0 {
			return false
		}
	}
	if e.Log != nil && (*e.Log < 0 || *e.Mtime < 0) {
		return false
	}
	return (e.Role == "root" || e.Role == "child") && validFXHost(e.Host) && e.Created != nil && *e.Created >= 0 && e.Updated != nil && *e.Updated >= 0 && e.Turns != nil && *e.Turns >= 0
}
func validFXHost(host string) bool {
	switch host {
	case "app", "ask", "acp", "sdk", "child":
		return true
	}
	return false
}

func fxCatalog(base string) (map[string]fxCatalogEntry, error) {
	entries := make(map[string]fxCatalogEntry)
	if err := checkStoreDirectory(base); err != nil {
		return nil, err
	}
	f, err := openSnapshotFile(filepath.Join(base, "index.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return entries, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	err = readFXFrames(f, info.Size(), true, func(line []byte) error {
		var e fxCatalogEntry
		if json.Unmarshal(line, &e) != nil || !sessionIDPattern.MatchString(e.ID) || strings.HasPrefix(e.ID, ".") || e.ID == "index.lock" || e.ID == "index.jsonl" {
			return nil
		}
		old := entries[e.ID]
		if old.Op == "del" {
			return nil
		}
		switch e.Op {
		case "put":
			if !e.validPut() {
				return nil
			}
			if old.Op == "put" {
				e.Opened[0] = max(old.Opened[0], e.Opened[0])
			}
		case "del":
			if e.TS == nil || *e.TS < 0 {
				return nil
			}
		case "opened":
			if old.Op == "put" && e.Host == "app" && e.TS != nil {
				old.Opened[0] = max(old.Opened[0], *e.TS)
			}
			return nil
		default:
			return nil
		}
		entries[e.ID] = e
		return nil
	})
	return entries, err
}

func fxCatalogSummary(base string, e fxCatalogEntry) (Summary, bool) {
	if e.Op != "put" || e.Role != "root" {
		return Summary{}, false
	}
	dir := filepath.Join(base, e.ID)
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() {
		return Summary{}, false
	}
	s := Summary{ID: e.ID, Workspace: *e.Workspace, Origin: *e.Workspace, Language: e.Language, Updated: *e.Updated, displaySummary: displaySummary{Title: e.Title, Created: *e.Created, Turns: *e.Turns}}
	path := filepath.Join(dir, "log.jsonl")
	if st, err := os.Lstat(path); err == nil && st.Mode().IsRegular() && (e.Log == nil || *e.Log != st.Size() || *e.Mtime != st.ModTime().UnixMilli()) {
		if actual, root, err := readFXJournal(path, e.ID, nil); err == nil {
			if !root {
				return Summary{}, false
			}
			s = actual
		}
	}
	s.fxJournal = true
	s.Turns = max(1, s.Turns)
	if s.Title == "" {
		s.Title = "Untitled session"
	}
	if s.Language == "" {
		s.Language = "und"
	}
	if e.Opened[0] > 0 {
		s.interactiveAt = time.UnixMilli(e.Opened[0]).UnixNano()
	}
	return s, true
}

type fxRecord struct {
	V, Seq                                   uint64
	TS                                       *int64
	Kind, Role, Host, Workspace, Key, Reason string
	Turn                                     uint64
	Type                                     string
	ID, Data, Value                          json.RawMessage
	Child, Outcome, Parent                   string
	WorkID                                   string `json:"work_id"`
	ForkedFrom                               *struct {
		Seq uint64
		ID  string
	} `json:"forked_from"`
	Text      string
	Blobs     []string
	Images    []legacyPromptImage
	State     json.RawMessage
	CoversSeq *uint64 `json:"covers_seq"`
	offset    int64
}

// Decode fields in the namespace of their event kind. A future event can
// use a familiar field name for a value of any type.
func (r *fxRecord) readBody(line []byte) bool {
	var fields map[string]any
	switch r.Kind {
	case "session_created":
		fields = map[string]any{"id": &r.ID, "role": &r.Role, "host": &r.Host, "workspace": &r.Workspace, "parent": &r.Parent, "forked_from": &r.ForkedFrom}
	case "turn_started", "turn_committed":
		fields = map[string]any{"turn": &r.Turn}
	case "turn_interrupted":
		fields = map[string]any{"turn": &r.Turn, "reason": &r.Reason}
	case "set":
		fields = map[string]any{"key": &r.Key, "value": &r.Value, "blobs": &r.Blobs}
	case "item":
		fields = map[string]any{"type": &r.Type, "data": &r.Data, "turn": &r.Turn, "blobs": &r.Blobs}
	case "compacted":
		fields = map[string]any{"data": &r.Data, "turn": &r.Turn}
	case "child_spawned", "child_finished":
		fields = map[string]any{"child": &r.Child, "work_id": &r.WorkID, "data": &r.Data}
		if r.Kind == "child_finished" {
			fields["outcome"] = &r.Outcome
		}
	case "snapshot":
		fields = map[string]any{"state": &r.State, "covers_seq": &r.CoversSeq}
	case "input_accepted":
		fields = map[string]any{"id": &r.ID, "text": &r.Text, "images": &r.Images, "blobs": &r.Blobs}
	case "input_delivered", "input_withdrawn":
		fields = map[string]any{"id": &r.ID}
	case "closed":
	default:
		return true
	}
	return json.Valid(line) && decodeFXFields(line, fields)
}

func readFXJournal(path, id string, visit func(fxRecord) error) (Summary, bool, error) {
	f, err := openSnapshotFile(path)
	if err != nil {
		return Summary{}, false, err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return Summary{}, false, err
	}
	return scanFXJournal(f, st.Size(), id, nil, visit)
}

func scanFXJournal(f io.Reader, size int64, id string, goodBytes *int64, visit func(fxRecord) error) (Summary, bool, error) {
	var s Summary
	var seq uint64
	var offset int64
	var role, original string
	var language, title json.RawMessage
	err := readFXFrames(f, size, false, func(line []byte) error {
		rec, ts, ok := parseFXHeader(line, seq+1)
		if !ok || ts > math.MaxInt64 {
			return ErrInvalidSessionFormat
		}
		stamp := int64(ts)
		rec.TS = &stamp
		if !rec.readBody(line) {
			return ErrInvalidSessionFormat
		}
		rec.offset = offset
		offset += int64(len(line))
		seq++
		if goodBytes != nil {
			*goodBytes += int64(len(line))
		}
		if seq == 1 {
			var headerID string
			if rec.Kind != "session_created" || json.Unmarshal(rec.ID, &headerID) != nil || headerID != id || !validFXHost(rec.Host) || (rec.Role != "root" && rec.Role != "child") {
				return ErrInvalidSessionFormat
			}
			s.ID = id
			s.Created = *rec.TS
			s.Updated = s.Created
			role = rec.Role
			original = rec.Workspace
			s.Workspace = original
			if visit != nil {
				return visit(rec)
			}
			return nil
		}
		switch rec.Kind {
		case "session_created":
			return ErrInvalidSessionFormat
		case "turn_committed", "turn_interrupted":
			s.Turns++
			if rec.Kind == "turn_interrupted" && rec.Reason == "crash" {
				break
			}
			fallthrough
		case "item", "turn_started":
			s.Updated = max(s.Created, *rec.TS)
		case "set":
			switch rec.Key {
			case "workspace":
				if json.Unmarshal(rec.Value, &s.Workspace) != nil {
					s.Workspace = original
				}
			case "language":
				language = rec.Value
			case "title":
				title = rec.Value
			}
		case "snapshot":
			var v struct {
				Title, Language        json.RawMessage
				Workspace              string
				Committed, Interrupted *int
			}
			if json.Unmarshal(rec.State, &v) != nil || v.Committed == nil || v.Interrupted == nil || *v.Committed < 0 || *v.Interrupted < 0 {
				return ErrInvalidSessionFormat
			}
			s.Turns = *v.Committed + *v.Interrupted
			language = v.Language
			title = v.Title
			s.Workspace = v.Workspace
			if s.Workspace == "" {
				s.Workspace = original
			}
		}
		if visit != nil {
			return visit(rec)
		}
		return nil
	})
	if err == nil && s.ID == "" {
		err = ErrInvalidSessionFormat
	}
	if err == nil && title != nil {
		if string(title) == "null" || json.Unmarshal(title, &s.Title) != nil {
			err = ErrInvalidFXSetting
		}
	}
	if err == nil {
		s.Language, err = fxLanguage(language)
	}
	s.Origin = s.Workspace
	return s, role == "root", err
}

func fxLanguage(raw json.RawMessage) (string, error) {
	if raw == nil {
		return "und", nil
	}
	var language string
	if json.Unmarshal(raw, &language) != nil {
		return "", ErrInvalidFXSetting
	}
	language = strings.Trim(language, " \t\r\n")
	if len(language) == 0 || len(language) > 24 {
		return "", ErrInvalidFXSetting
	}
	return language, nil
}
