package hooks

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"gx/internal/filelock"
	"gx/internal/safepath"
)

type LogEntry struct {
	TimeMS    int64   `json:"time_ms"`
	Event     string  `json:"event"`
	Match     *string `json:"match"`
	Surface   string  `json:"surface"`
	SessionID *string `json:"session_id"`
	Ran       int     `json:"ran"`
	Decision  string  `json:"decision"`
	DecidedBy *string `json:"decided_by"`
	Reason    *string `json:"reason"`
	Notices   int     `json:"notices"`
}

type LogSnapshot struct {
	Kind    string     `json:"kind"`
	File    string     `json:"file"`
	Entries []LogEntry `json:"entries"`
	Skipped int        `json:"skipped_lines"`
}

const rotateBytes = 1 << 20
const maxReadBytes = 16 << 20

var logMu sync.Mutex
var ErrLogTooLarge = errors.New("hook log exceeds 16 MiB")

func recordRun(root string, ev Event, outcome Outcome, cancelled bool) {
	changed := []string{}
	for _, n := range outcome.Notices {
		if n.Kind == "changed" {
			changed = append(changed, n.ID)
		}
	}
	if root == "" || outcome.Ran == 0 && len(changed) == 0 {
		return
	}
	entry := LogEntry{TimeMS: time.Now().UnixMilli(), Event: ev.Name, Surface: ev.Surface, Ran: outcome.Ran, Decision: outcome.Decision, DecidedBy: outcome.DecidedBy, Notices: len(outcome.Notices)}
	if ev.Match != "" || ev.HasMatch {
		entry.Match = &ev.Match
	}
	if ev.SessionID != "" {
		entry.SessionID = &ev.SessionID
	}
	if cancelled {
		entry.Decision = "cancelled"
		entry.DecidedBy = nil
	} else if outcome.Reason != nil {
		r := []rune(*outcome.Reason)
		text := string(r[:min(200, len(r))])
		entry.Reason = &text
	}
	line, err := json.Marshal(struct {
		LogEntry
		Changed []string `json:"changed"`
	}{entry, changed})
	if err == nil {
		_ = appendRun(root, append(line, '\n'))
	}
}

// A log failure cannot change a hook's decision. Serialize local writers and
// skip a busy cross-process log instead of delaying the agent's turn.
func appendRun(root string, line []byte) error {
	logMu.Lock()
	defer logMu.Unlock()
	dir := filepath.Join(root, "logs")
	if err := os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	dir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return err
	}
	path := filepath.Join(dir, "hooks.jsonl")
	lock, err := filelock.TryForPath(path)
	if err != nil {
		return err
	}
	defer lock.Close()
	info, err := os.Lstat(path)
	if err == nil {
		if !info.Mode().IsRegular() {
			return errors.New("hook log is not a regular file")
		}
		if info.Size() > rotateBytes {
			if err := os.Rename(path, path+".1"); err != nil {
				return err
			}
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	f, err := openLogAppend(path)
	if err != nil {
		return err
	}
	defer f.Close()
	info, err = f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return errors.New("hook log is not a regular file")
	}
	_, err = f.Write(line)
	return err
}

// Read newest rows first so a large or malformed file cannot allocate one
// pointer per historical line. The report presents the selected rows oldest first.
func ReadLog(root string, limit uint64) (LogSnapshot, error) {
	path := filepath.Join(root, "logs", "hooks.jsonl")
	log := LogSnapshot{Kind: "hook_log", File: path, Entries: []LogEntry{}}
	var current os.FileInfo
	for _, file := range []string{path, path + ".1"} {
		data, info, err := readLogFile(file)
		if err != nil {
			return log, err
		}
		// Rotation between opens can expose the same file under both names.
		if current != nil && info != nil && os.SameFile(current, info) {
			continue
		}
		current = info
		for len(data) > 0 && limit > 0 {
			i := bytes.LastIndexByte(data, '\n')
			row := data[i+1:]
			if i < 0 {
				data = nil
			} else {
				data = data[:i]
			}
			if len(row) == 0 {
				continue
			}
			limit--
			if entry, ok := parseLogEntry(row); ok {
				log.Entries = append(log.Entries, entry)
			} else {
				log.Skipped++
			}
		}
	}
	slices.Reverse(log.Entries)
	return log, nil
}

func readLogFile(path string) ([]byte, os.FileInfo, error) {
	real, err := filepath.EvalSymlinks(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	real, err = filepath.Abs(real)
	if err != nil {
		return nil, nil, err
	}
	f, err := safepath.Open(real, false)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if info.Size() > maxReadBytes {
		return nil, nil, ErrLogTooLarge
	}
	data, err := io.ReadAll(io.LimitReader(f, maxReadBytes+1))
	if len(data) > maxReadBytes {
		return nil, nil, ErrLogTooLarge
	}
	return data, info, err
}

func parseLogEntry(row []byte) (LogEntry, bool) {
	var e LogEntry
	var fields map[string]json.RawMessage
	if json.Unmarshal(row, &fields) != nil {
		return e, false
	}
	for _, key := range []string{"match", "session_id", "decided_by", "reason"} {
		if fields[key] == nil {
			return e, false
		}
	}
	for _, key := range []string{"time_ms", "event", "surface", "ran", "decision", "notices"} {
		if fields[key] == nil || string(fields[key]) == "null" {
			return e, false
		}
	}
	err := json.Unmarshal(row, &e)
	return e, err == nil && e.Ran >= 0 && e.Notices >= 0
}
