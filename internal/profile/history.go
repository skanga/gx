package profile

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"time"
	"unicode/utf8"

	"gx/internal/filelock"
	"gx/internal/jsonwire"
	"gx/internal/safepath"
)

// The rename succeeded, but a crash could still lose the directory entry.
type directorySyncError struct{ error }

func (e *directorySyncError) Unwrap() error { return e.error }

func replaceFile(path string, b []byte) error {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, ".saving-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	if err = os.Rename(f.Name(), path); err != nil {
		return err
	}
	if err := filelock.SyncDir(dir); err != nil {
		return &directorySyncError{err}
	}
	return nil
}

func historyPath(root, repo string) string {
	return filepath.Join(root, "history", fmt.Sprintf("%x.json", sha256.Sum256([]byte(repo))))
}

func legacyPrompts(root, repo string) ([]string, error) {
	path := historyPath(root, repo)
	f, err := safepath.OpenSessionFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, historySizeLimit+1))
	if err != nil {
		return nil, err
	}
	if len(raw) > historySizeLimit {
		return nil, errors.New("invalid prompt history file")
	}
	var rows []string
	err = json.Unmarshal(raw, &rows)
	return rows, err
}

const (
	historyRecordLimit = 256 << 10
	historySizeLimit   = 1 << 20
	recallLimit        = 100
)

type promptRecord struct {
	Version   int                   `json:"schema_version"`
	Timestamp *int64                `json:"timestamp_ms"`
	Workspace string                `json:"workspace_root"`
	Text      *jsonwire.DurableText `json:"text"`
}

// scanPrompts visits complete records newest first. Return the byte just after
// the last complete line so the next writer can discard a torn append.
func scanPrompts(f *os.File, size int64, visit func(promptRecord, []byte) bool) (int64, error) {
	var block [64 << 10]byte
	var suffix []byte
	var complete int64
	oversized := false
	process := func(piece []byte) bool {
		if complete == 0 || oversized || len(piece)+len(suffix)+1 > historyRecordLimit {
			return true
		}
		raw := append(piece[:len(piece):len(piece)], suffix...)
		var row promptRecord
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&row) != nil || row.Version != 1 || row.Timestamp == nil || row.Text == nil || !filepath.IsAbs(row.Workspace) || decoder.Decode(new(any)) != io.EOF {
			return true
		}
		return visit(row, raw)
	}
	for end := size; end > 0; {
		start := max(int64(0), end-int64(len(block)))
		chunk := block[:end-start]
		if _, err := f.ReadAt(chunk, start); err != nil {
			return 0, err
		}
		for {
			i := bytes.LastIndexByte(chunk, '\n')
			if i < 0 {
				break
			}
			if complete == 0 {
				complete = start + int64(i) + 1
			} else if !process(chunk[i+1:]) {
				return complete, nil
			}
			suffix = nil
			oversized = false
			chunk = chunk[:i]
		}
		if complete != 0 && !oversized && len(chunk) > 0 {
			if len(chunk)+len(suffix)+1 > historyRecordLimit {
				oversized = true
				suffix = nil
			} else {
				suffix = append(append([]byte(nil), chunk...), suffix...)
			}
		}
		end = start
	}
	process(nil)
	return complete, nil
}

func openPromptJournal(root string, writable bool) (*os.File, int64, error) {
	f, err := safepath.OpenSessionFile(filepath.Join(root, "history.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	info, err := f.Stat()
	if err == nil && runtime.GOOS != "windows" && info.Mode().Perm() != 0600 {
		if writable {
			err = f.Chmod(0600)
		} else {
			err = errors.New("history.jsonl requires permissions 0600")
		}
	}
	if err != nil {
		f.Close()
		return nil, 0, err
	}
	return f, info.Size(), nil
}

func RecentPrompts(root, workspace string) ([]string, error) {
	f, size, err := openPromptJournal(root, false)
	if err != nil {
		return nil, err
	}
	var rows []string
	if f != nil {
		defer f.Close()
		_, err = scanPrompts(f, size, func(row promptRecord, _ []byte) bool {
			if row.Workspace == workspace {
				rows = append(rows, string(*row.Text))
			}
			return len(rows) < recallLimit
		})
		if err != nil {
			return nil, err
		}
		slices.Reverse(rows)
	}
	if len(rows) == recallLimit {
		return rows, nil
	}
	old, err := legacyPrompts(root, workspace)
	if err != nil {
		return nil, err
	}
	return append(old[max(0, len(old)+len(rows)-recallLimit):], rows...), nil
}

// fx and gx writers sharing an imported profile serialize on history.lock.
func lockPromptJournal(root string) (*os.File, error) {
	path := filepath.Join(root, "history.lock")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if errors.Is(err, os.ErrExist) {
		f, err = safepath.OpenSessionFile(path)
	}
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	for {
		err = filelock.TryExclusive(f)
		if err == nil {
			return f, nil
		}
		if !errors.Is(err, filelock.ErrBusy) {
			f.Close()
			return nil, err
		}
		select {
		case <-ctx.Done():
			f.Close()
			return nil, err
		case <-time.After(15 * time.Millisecond):
		}
	}
}

func RememberPrompt(root, workspace, line string) error {
	if line == "" || len(line) > historyRecordLimit {
		return nil
	}
	// HTML characters in ordinary prompts are literal in fx's JSONL records.
	var text any = line
	if !utf8.ValidString(line) {
		text = jsonwire.DurableText(line)
	}
	var buf bytes.Buffer
	encoder := json.NewEncoder(&buf)
	encoder.SetEscapeHTML(false)
	err := encoder.Encode(struct {
		Version   int    `json:"schema_version"`
		Timestamp int64  `json:"timestamp_ms"`
		Workspace string `json:"workspace_root"`
		Text      any    `json:"text"`
	}{1, time.Now().UnixMilli(), workspace, text})
	if err != nil {
		return err
	}
	raw := buf.Bytes()
	if len(raw) > historyRecordLimit {
		return nil
	}
	if err = os.MkdirAll(root, 0700); err != nil {
		return err
	}
	path := filepath.Join(root, "history.jsonl")
	lock, err := lockPromptJournal(root)
	if err != nil {
		return err
	}
	defer lock.Close()
	f, size, err := openPromptJournal(root, true)
	if err != nil {
		return err
	}
	if f == nil {
		return replaceFile(path, raw)
	}
	defer f.Close()
	duplicate := false
	end, err := scanPrompts(f, size, func(row promptRecord, _ []byte) bool {
		if row.Workspace != workspace {
			return true
		}
		duplicate = string(*row.Text) == line
		return false
	})
	if err != nil {
		return err
	}
	if duplicate && end == size {
		return nil
	}
	if duplicate {
		raw = nil
	}
	var data []byte
	if end+int64(len(raw)) <= historySizeLimit {
		data = make([]byte, end, int(end)+len(raw))
		if _, err = f.ReadAt(data, 0); err != nil {
			return err
		}
	} else {
		// Compact across workspaces, retaining the latest 1000 whole records.
		remaining := historySizeLimit - len(raw)
		limit := 1000
		if len(raw) > 0 {
			limit--
		}
		var lines [][]byte
		_, err = scanPrompts(f, end, func(_ promptRecord, record []byte) bool {
			if len(record)+1 > remaining {
				return false
			}
			lines = append(lines, bytes.Clone(record))
			remaining -= len(record) + 1
			return len(lines) < limit
		})
		if err != nil {
			return err
		}
		for _, record := range slices.Backward(lines) {
			data = append(data, record...)
			data = append(data, '\n')
		}
	}
	if err := f.Close(); err != nil {
		return err
	}
	return replaceFile(path, append(data, raw...))
}
