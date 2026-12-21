package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gx/internal/jsonwire"
	"gx/internal/safepath"
)

var errBackManifest = errors.New("invalid workspace manifest")

type backManifest struct {
	fields         map[string]json.RawMessage
	files          map[string]syncRecord
	brought        *broughtHistory
	spent, skipped []string
}

func (s persistentSandbox) readBackManifest() (backManifest, error) {
	var m backManifest
	b, err := readBounded(filepath.Join(s.dir.Name(), "manifest.json"), 64<<20)
	if err != nil {
		return m, err
	}
	if gen, ok := decodeGeneration(b); !ok || gen == "" {
		return m, errBackManifest
	}
	if err := json.Unmarshal(b, &m.fields); err != nil {
		return m, err
	}
	m.files = map[string]syncRecord{}
	m.brought = &broughtHistory{}
	for k, v := range map[string]any{"files": &m.files, "brought": m.brought, "spent_stamps": &m.spent, "skipped": &m.skipped} {
		if raw := m.fields[k]; raw != nil {
			if err := json.Unmarshal(raw, v); err != nil {
				return m, err
			}
		}
	}
	return m, nil
}

func (m backManifest) save(dir *os.File) error {
	if len(m.files) > 100000 || m.brought.order.Len() > 100000 {
		return errors.New("workspace record exceeds 100000 files")
	}
	var err error
	for k, v := range map[string]any{"files": m.files, "brought": m.brought} {
		m.fields[k], err = json.Marshal(v)
		if err != nil {
			return err
		}
	}
	b, err := json.Marshal(m.fields)
	if err != nil {
		return err
	}
	if len(b) > 64<<20 {
		return errors.New("workspace manifest exceeds 64 MiB")
	}
	return replaceRecord(dir, "manifest.json", b)
}

type backJournalEntry struct {
	Kind  string `json:"k"`
	Name  string `json:"p"`
	Size  *int64 `json:"s"`
	Mtime *int64 `json:"m"`
	Hash  string `json:"h"`
}

const backJournalName = "manifest.journal"

// Called under the repository lock before either direction of sync. A crash
// can cut off the last line. Only newline-terminated records are durable.
func (s persistentSandbox) foldBackJournal() (bool, error) {
	b, err := readBounded(filepath.Join(s.dir.Name(), backJournalName), 16<<20)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	setAside := func() (bool, error) {
		err := installBackTemp(s.dir, backJournalName, backJournalName+".damaged", true)
		return err == nil, err
	}
	m, err := s.readBackManifest()
	if errors.Is(err, errBackManifest) || errors.Is(err, os.ErrNotExist) {
		return setAside()
	}
	if err != nil {
		return false, err
	}
	for {
		line, rest, ok := bytes.Cut(b, []byte{'\n'})
		if !ok {
			break
		}
		b = rest
		var e backJournalEntry
		if !jsonwire.Valid(line) || json.Unmarshal(line, &e) != nil || (e.Kind != "f" && e.Kind != "b") || !validBackName(e.Name) || e.Size == nil || *e.Size < 0 || e.Mtime == nil || !lowerHex(e.Hash, 64) {
			return setAside()
		}
		file := syncRecord{Size: *e.Size, Mtime: *e.Mtime, Hash: e.Hash}
		if e.Kind == "b" {
			m.brought.returned(e.Name, file)
		} else {
			m.files[e.Name] = file
		}
	}
	if err := m.save(s.dir); err != nil {
		return false, err
	}
	return false, removeStateFile(s.dir, backJournalName)
}

type pendingBackRun struct {
	Stamp    string     `json:"stamp"`
	Started  int64      `json:"started_ms"`
	Baseline []backFile `json:"baseline"`
}

func (s persistentSandbox) savePendingBack(runID string, started int64, baseline map[string]backFile) error {
	if !lowerHex(runID, 16) {
		return os.ErrInvalid
	}
	p := pendingBackRun{Stamp: "fx-stamp-" + runID, Started: started}
	if baseline != nil {
		p.Baseline = make([]backFile, 0, len(baseline))
		for _, v := range baseline {
			p.Baseline = append(p.Baseline, v)
		}
		sort.Slice(p.Baseline, func(i, j int) bool { return p.Baseline[i].Rel < p.Baseline[j].Rel })
	}
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	dir, err := consentDir(s.dir, "pending")
	if err != nil {
		return err
	}
	defer dir.Close()
	return replaceRecord(dir, runID, b)
}

// An absent baseline belongs to an interrupted command. A present, empty one
// belongs to a completed command and can select the output recovery window.
func parsePendingBackRun(data []byte, id string) (pendingBackRun, bool) {
	var fields map[string]json.RawMessage
	var p pendingBackRun
	var started *int64
	if !jsonwire.Valid(data) || json.Unmarshal(data, &fields) != nil ||
		json.Unmarshal(fields["stamp"], &p.Stamp) != nil || p.Stamp != "fx-stamp-"+id ||
		json.Unmarshal(fields["started_ms"], &started) != nil || started == nil {
		return p, false
	}
	p.Started = *started
	raw := fields["baseline"]
	if raw == nil || string(raw) == "null" {
		return p, true
	}
	var rows []map[string]json.RawMessage
	if json.Unmarshal(raw, &rows) != nil || len(rows) > 10000 {
		return p, false
	}
	p.Baseline = make([]backFile, 0, len(rows))
	for _, row := range rows {
		var rel string
		var size, mtime *int64
		if json.Unmarshal(row["rel"], &rel) != nil || rel == "" || len(rel) > 1024 ||
			json.Unmarshal(row["size"], &size) != nil || size == nil || *size < 0 ||
			json.Unmarshal(row["mtime_ns"], &mtime) != nil || mtime == nil {
			return p, false
		}
		p.Baseline = append(p.Baseline, backFile{rel, *size, *mtime})
	}
	return p, true
}

func (s persistentSandbox) pendingBackRuns() ([]pendingBackRun, error) {
	dir, err := safepath.Open(filepath.Join(s.dir.Name(), "pending"), true)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	var result []pendingBackRun
	for _, e := range entries {
		if !e.Type().IsRegular() || !lowerHex(e.Name(), 16) {
			continue
		}
		b, err := readBounded(filepath.Join(dir.Name(), e.Name()), 4<<20)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		p, ok := parsePendingBackRun(b, e.Name())
		if !ok {
			continue
		}
		result = append(result, p)
	}
	sort.SliceStable(result, func(i, j int) bool { return result[i].Started < result[j].Started })
	return result, nil
}

func backNames(groups ...[]string) []string {
	out := []string{}
	seen := map[string]bool{}
	for _, group := range groups {
		for _, name := range group {
			if !seen[name] {
				seen[name] = true
				out = append(out, name)
			}
		}
	}
	return out
}

func (r *backReport) pendingNames(deferred []string) []string {
	names := backNames(r.Overflow, deferred)
	r.OverLimit = min(len(names), 10000)
	r.Untracked = len(names) - r.OverLimit
	return names[:r.OverLimit]
}

func (s persistentSandbox) returnWorkspace(ctx context.Context, session sandboxSession, root, runID string, roots []string, baseline map[string]backFile) (backReport, error) {
	var report backReport
	lock, err := lockRunnerFile(ctx, s.dir, "lock")
	if err != nil {
		return report, err
	}
	defer lock.Close()
	if _, err := s.foldBackJournal(); err != nil {
		return report, err
	}
	m, err := s.readBackManifest()
	if err != nil {
		return report, err
	}
	runs, err := s.pendingBackRuns()
	if err != nil {
		return report, err
	}
	own := "fx-stamp-" + runID
	baselines := map[string]map[string]backFile{own: baseline}
	var stamps []backStamp
	for _, p := range runs {
		stamps = append(stamps, backStamp{p.Stamp, p.Baseline != nil})
		set := map[string]backFile{}
		for _, v := range p.Baseline {
			for _, r := range roots {
				if v.Rel == r || strings.HasPrefix(v.Rel, r+"/") {
					set[v.Rel] = v
					break
				}
			}
		}
		baselines[p.Stamp] = set
	}
	var journal *os.File
	defer func() {
		if journal != nil {
			journal.Close()
		}
	}()
	a := backArchive{root: root, tracked: m.files, brought: m.brought, record: func(name string, v syncRecord, tracked bool) error {
		if journal == nil {
			journal, err = newBackTemp(s.dir, backJournalName, 0600)
			if err != nil {
				return err
			}
		}
		k := "b"
		if tracked {
			k = "f"
		}
		if err := json.NewEncoder(journal).Encode(backJournalEntry{k, name, &v.Size, &v.Mtime, v.Hash}); err != nil {
			return err
		}
		return journal.Sync()
	}}
	report, notes, err := s.fetchBack(ctx, session, root, runID, stamps, m.spent, baselines, a)
	if err != nil {
		return report, err
	}
	for _, p := range notes.Gone {
		delete(m.files, p)
	}
	pending := report.pendingNames(notes.Deferred)
	skipped := backNames(m.skipped, notes.Skipped)
	report.Big += len(skipped) - len(backNames(m.skipped))
	spent := backNames([]string{own}, notes.Covered)
	for key, values := range map[string][]string{
		"pending_back": pending,
		"spent_stamps": spent[:min(len(spent), 10000)],
		"skipped":      skipped[:min(len(skipped), 100000)],
	} {
		m.fields[key], err = json.Marshal(values)
		if err != nil {
			return report, err
		}
	}
	if err := m.save(s.dir); err != nil {
		return report, err
	}
	if journal != nil {
		if err := journal.Close(); err != nil {
			return report, err
		}
		journal = nil
		if err := removeStateFile(s.dir, backJournalName); err != nil {
			return report, err
		}
	}
	finished := map[string]bool{}
	for _, n := range notes.Covered {
		finished[n] = true
	}
	for _, n := range notes.Missing {
		finished[n] = true
	}
	if len(runs) > 0 {
		dir, err := safepath.Open(filepath.Join(s.dir.Name(), "pending"), true)
		if err != nil {
			return report, err
		}
		defer dir.Close()
		for _, p := range runs {
			if finished[p.Stamp] {
				if err := removeStateFile(dir, strings.TrimPrefix(p.Stamp, "fx-stamp-")); err != nil {
					return report, err
				}
			}
		}
	}
	return report, nil
}
