package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

type CorruptFXJournal struct{ ID string }

func (e *CorruptFXJournal) Error() string {
	return fmt.Sprintf("session %s is corrupt; run `gx session recover %s`", e.ID, e.ID)
}

func (e *CorruptFXJournal) Unwrap() error { return ErrInvalidSessionFormat }

// Pin each journal independently. A root fork ends at the latest finished
// turn. Its children are read as of that boundary's timestamp.
func forkFXJournal(root, id string) (ForkResult, error) {
	base, err := sessionCatalogDir(root)
	if err != nil {
		return ForkResult{}, err
	}
	v2 := filepath.Join(base, "v2")
	if err := checkStoreDirectory(v2); err != nil {
		return ForkResult{}, err
	}
	dst, err := copyFXForkMember(root, filepath.Join(v2, id), id, "", "", nil, 0)
	if errors.Is(err, ErrInvalidSessionFormat) {
		return ForkResult{}, &CorruptFXJournal{ID: id}
	}
	if err != nil {
		return ForkResult{}, err
	}
	defer dst.Close()
	return ForkResult{Kind: "session_fork", SourceID: id, ForkID: dst.ID(), Repository: dst.state.workspace(), Turns: dst.state.restoredHistoryLen(), CopiedAgents: len(dst.state.Children), FilesComplete: dst.copyRecoverySideFiles(id)}, nil
}

func copyFXForkMember(root, dir, id, parent, workspace string, child *fxChild, cutTime int64) (*Session, error) {
	if err := checkLegacyMemberDir(dir); err != nil {
		return nil, err
	}
	file, err := openSnapshotFile(filepath.Join(dir, "log.jsonl"))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	view := fxJournalView{dir: dir, bounded: true, file: file, fork: true}
	var offset int64
	var started bool
	var origin string
	var forkSeq, cutSeq uint64
	var registrations []string
	var readingRegistrations bool
	limit := errors.New("reached parent fork time")
	scan := func(size int64, count *int64, visit func(fxRecord) error) (Summary, bool, error) {
		return scanFXJournal(io.NewSectionReader(file, 0, size), size, id, count, visit)
	}
	verified := make(map[string]bool)
	latest, _, err := scan(info.Size(), &offset, func(r fxRecord) error {
		if child == nil {
			view.conversion.observe(r)
		}
		if r.Kind == "session_created" {
			if (r.Role == "root") != (child == nil) || child != nil && r.Parent != parent {
				return os.ErrNotExist
			}
			origin = r.Workspace
			if child == nil && r.ForkedFrom != nil {
				forkSeq = r.ForkedFrom.Seq
				readingRegistrations = forkSeq > 0
			}
		} else if child != nil && *r.TS > cutTime {
			return limit
		}
		if readingRegistrations && r.Seq > forkSeq {
			switch r.Kind {
			case "child_spawned":
				registrations = append(registrations, r.Child)
			case "child_finished":
			default:
				readingRegistrations = false
			}
		}
		if child != nil {
			if r.Kind == "item" || r.Kind == "set" {
				if err := verifyFXRecordBlobs(dir, r, verified); err != nil {
					return err
				}
			}
			switch r.Kind {
			case "turn_started":
				view.cancelTurn = r.Turn
			case "turn_committed", "turn_interrupted":
				view.cancelTurn = 0
			}
		}
		if r.Kind == "turn_started" {
			started = true
		}
		if child != nil || !started || r.Kind == "turn_committed" || r.Kind == "turn_interrupted" {
			view.length, view.cutTime, cutSeq = offset, *r.TS, r.Seq
		}
		return nil
	})
	if err != nil && !errors.Is(err, limit) && !(child != nil && view.length > 0 && errors.Is(err, ErrInvalidSessionFormat)) {
		return nil, err
	}
	var family fxFamily
	var moved json.RawMessage
	at, _, err := scan(view.length, nil, func(r fxRecord) error {
		if r.Kind == "item" || r.Kind == "set" {
			if err := verifyFXRecordBlobs(dir, r, verified); err != nil {
				return err
			}
		}
		if r.Kind == "set" && r.Key == "moved_files" {
			moved = r.Value
		}
		if r.Kind == "session_created" && cutSeq <= forkSeq {
			// Fold the original roster so registrations after the cut can
			// be traced to the child they replaced.
			r.ForkedFrom = nil
		}
		return family.observe(r)
	})
	if err != nil {
		return nil, err
	}
	if cutSeq <= forkSeq {
		copies := make(map[string]string)
		var owned []fxChild
		for _, copyID := range registrations {
			original, err := findForkChildOrigin(filepath.Dir(dir), copyID, family)
			if err != nil {
				return nil, err
			}
			if original != nil {
				copies[original.id] = copyID
				owned = append(owned, *original)
			}
		}
		family.children = owned
		view.childCopies = copies
	}
	if child == nil {
		at.Title = latest.Title
		if at.Title != "" && !strings.HasSuffix(at.Title, " (fork)") {
			at.Title += " (fork)"
		}
		at.Workspace = latest.Workspace
	} else {
		at.Workspace = workspace
	}
	if at.Workspace == "" {
		at.Workspace = origin
	}
	dst, err := newSavedCopy(root, at.Workspace)
	if err != nil {
		return nil, err
	}
	if err := dst.importFXJournal(at.Workspace, view, at, family, child, moved); err != nil {
		dst.Close()
		return nil, err
	}
	return dst, nil
}

func (v fxJournalView) finishFork(dst *Session, state *snapshot, family fxFamily, source string, root bool) error {
	state.trimForkHistory(dst.id, len(state.Messages))
	state.Children, state.ChildOrder = nil, nil
	remapped := make(map[string]string)
	if root {
		for _, c := range family.addressed().children {
			if c.closed || c.outcome == "lost" {
				continue
			}
			if !validID(c.id) || c.name == "" {
				return ErrInvalidSessionFormat
			}
			if c.open {
				c.outcome, c.open = "cancelled", false
			}
			profile, err := childProfile(dst.canonicalProfile, dst.id, true)
			if err != nil {
				return err
			}
			id := c.id
			if copyID := v.childCopies[id]; copyID != "" {
				id = copyID
			}
			s, err := copyFXForkMember(profile, filepath.Join(filepath.Dir(v.dir), id), id, source, state.workspace(), &c, v.cutTime)
			if err != nil {
				return err
			}
			if err := s.Close(); err != nil {
				return err
			}
			if state.Children == nil {
				state.Children = make(map[string]string)
			}
			state.Children[c.name] = s.id
			state.ChildOrder = append(state.ChildOrder, c.name)
			remapped[c.id] = s.id
		}
	}
	state.rebindForkSeals(remapped)
	return nil
}

// An fx fork registers its child copies after the copied turns. Follow their
// headers back to the roster at the selected boundary, even across older forks.
func findForkChildOrigin(base, id string, family fxFamily) (*fxChild, error) {
	headerRead := errors.New("read child header")
	for range 64 {
		if !validID(id) {
			return nil, ErrInvalidSessionFormat
		}
		dir := filepath.Join(base, id)
		if err := checkStoreDirectory(dir); err != nil {
			return nil, err
		}
		var origin string
		_, _, err := readFXJournal(filepath.Join(dir, "log.jsonl"), id, func(r fxRecord) error {
			if r.ForkedFrom != nil {
				origin = r.ForkedFrom.ID
			}
			return headerRead
		})
		if errors.Is(err, os.ErrNotExist) || errors.Is(err, ErrInvalidSessionFormat) {
			return nil, nil
		}
		if err != nil && !errors.Is(err, headerRead) {
			return nil, err
		}
		if origin == "" {
			return nil, nil
		}
		if i, ok := family.byID[origin]; ok {
			return &family.children[i], nil
		}
		id = origin
	}
	return nil, nil
}
