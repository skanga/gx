package monitor

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf8"

	"gx/internal/jsonwire"
	"gx/internal/safepath"
)

const maxRecordEntries = 16
const maxRecordText = 4096

type Entry struct {
	Label   string `json:"label"`
	Command string `json:"command"`
}

func (d LogDirectory) Save(entries []Entry) error {
	if d.root == "" {
		return nil
	}
	if len(entries) > 0 {
		if err := os.Mkdir(d.root, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
	}
	info, err := os.Lstat(d.root)
	if len(entries) == 0 && errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return errors.New("monitor record directory is not a directory")
	}
	path := filepath.Join(d.root, d.session+".json")
	if len(entries) == 0 {
		err := os.Remove(path)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	f, err := os.CreateTemp(d.root, ".monitors-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	encoder := json.NewEncoder(f)
	encoder.SetEscapeHTML(false)
	saved := make([]Entry, min(len(entries), maxRecordEntries))
	for i := range saved {
		saved[i] = Entry{Label: cappedRecordText(entries[i].Label), Command: cappedRecordText(entries[i].Command)}
	}
	doc := struct {
		Monitors []Entry `json:"monitors"`
	}{saved}
	err = encoder.Encode(doc)
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

// RestartNote reads commands as inert data. Damaged records and individual
// rows with missing commands follow fx's empty-record and skip-row behavior.
func (d LogDirectory) RestartNote() string {
	if d.root == "" {
		return ""
	}
	path := filepath.Join(d.root, d.session+".json")
	f, err := safepath.Open(path, false)
	if err != nil {
		return ""
	}
	defer f.Close()
	const limit = 64 << 10
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(raw) > limit {
		return ""
	}
	var doc struct {
		Monitors []json.RawMessage `json:"monitors"`
	}
	if !jsonwire.Valid(raw) || json.Unmarshal(raw, &doc) != nil {
		return ""
	}
	var note strings.Builder
	n := 0
	for _, item := range doc.Monitors {
		var fields map[string]json.RawMessage
		if json.Unmarshal(item, &fields) != nil {
			continue
		}
		entry := Entry{Label: recordText(fields["label"]), Command: recordText(fields["command"])}
		if entry.Command == "" {
			continue
		}
		if n == 0 {
			note.WriteString("gx restarted, and these monitors ended with it. After a crash a command may still run, so check before you start one again. Start them again with the monitor tool if you still need them:\n")
		}
		b, _ := json.Marshal(entry)
		note.WriteString("- ")
		note.Write(b)
		note.WriteByte('\n')
		n++
		if n == maxRecordEntries {
			break
		}
	}
	return note.String()
}

func recordText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) != nil {
		return ""
	}
	return cappedRecordText(text)
}

func cappedRecordText(text string) string {
	if len(text) <= maxRecordText {
		return text
	}
	end := maxRecordText
	for !utf8.RuneStart(text[end]) {
		end--
	}
	return text[:end]
}
