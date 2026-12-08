package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"gx/internal/filelock"
	"gx/internal/model"
)

var errUnfinishedFXTurn = errors.New("gx cannot import an open fx journal turn yet")

// A shared lease pins the source while gx creates its independently writable copy.
func openFXConversation(root, repo, id, dir string, rebind bool) (*Session, error) {
	if err := checkStoreDirectory(dir); err != nil {
		return nil, err
	}
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0022 != 0 {
		return nil, ErrUnsafeRecoveryPath
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			return nil, err
		}
		if info.Mode()&os.ModeSymlink != 0 || (runtime.GOOS != "windows" && info.Mode().Perm()&0022 != 0) {
			return nil, ErrUnsafeRecoveryPath
		}
	}
	lock, err := openSnapshotFile(filepath.Join(dir, "lock"))
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if err = filelock.TryShared(lock); err != nil {
		return nil, err
	}
	summary, isRoot, err := readFXJournal(filepath.Join(dir, "log.jsonl"), id, nil)
	if err != nil {
		return nil, err
	}
	if !isRoot || (!rebind && summary.Workspace != repo) {
		return nil, os.ErrNotExist
	}
	if !filepath.IsAbs(summary.Workspace) {
		return nil, ErrInvalidSessionFormat
	}
	dst, err := sessionDir(root, summary.Workspace)
	if err != nil {
		return nil, err
	}
	if err = ensureDir(dst); err != nil {
		return nil, err
	}
	s, err := lockSession(dst, repo, id)
	if err != nil {
		return nil, err
	}
	if err = s.load(repo, rebind); errors.Is(err, os.ErrNotExist) {
		if _, e := os.Lstat(s.path); errors.Is(e, os.ErrNotExist) {
			err = s.importFXJournal(repo, dir, summary)
		}
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (s *Session) importFXJournal(repo, dir string, summary Summary) error {
	state := snapshot{Version: 1, Repository: summary.Workspace, Workspace: repo, Title: summary.Title, Language: summary.Language}
	pendingInputs := make(map[uint64]bool)
	observe := func(r fxRecord) error {
		switch r.Kind {
		case "set":
			switch r.Key {
			case "prefs", "permissions":
				value, err := fxPiece(dir, r.Value)
				if err != nil {
					return err
				}
				if r.Key == "permissions" {
					state.SavedPermissions, err = decodeSavedPermissions(value)
					return err
				}
				var prefs legacyHeader
				if json.Unmarshal(value, &prefs) != nil || !model.ValidModelID(prefs.Model) {
					return ErrInvalidSessionFormat
				}
				connection := string(prefs.Provider)
				if connection == "" {
					connection = "gateway"
				}
				state.Model = &modelPreference{Connection: connection, ID: prefs.Model}
				state.Effort, state.Fast, state.Ultrafast = prefs.Effort, prefs.Fast, prefs.Ultrafast
			case "client_prompt":
				return json.Unmarshal(r.Value, &state.ClientPrompt)
			case "usage":
				var usage model.Usage
				if err := json.Unmarshal(r.Value, &usage); err != nil {
					return err
				}
				state.ImportedUsage = &usage
			case "workspace", "language", "title":
			default:
				return fmt.Errorf("gx cannot import fx setting %s yet", r.Key)
			}
		case "item":
			switch r.Type {
			case "user", "assistant", "tool_call", "tool_result", "interruption", "turn_end", "steering",
				"toolbox_menu", "toolbox_noted", "runtime_context", "model_call", "recovery", "model_recovery", "own_resend", "turn_effort":
			default:
				return fmt.Errorf("gx cannot import fx turn item %s yet", r.Type)
			}
		case "input_accepted", "input_delivered", "input_withdrawn":
			var id uint64
			if json.Unmarshal(r.ID, &id) != nil || id == 0 {
				return ErrInvalidSessionFormat
			}
			if r.Kind == "input_accepted" {
				pendingInputs[id] = true
			} else {
				delete(pendingInputs, id)
			}
		case "turn_started", "turn_committed", "turn_interrupted", "closed", "snapshot":
		default:
			return fmt.Errorf("gx cannot import fx journal record %s yet", r.Kind)
		}
		return nil
	}
	err := s.replayLegacyTurns(&state, dir, restoreFXImages, func(emit legacyEventSink) error {
		visit := func(r fxRecord) error {
			if err := observe(r); err != nil {
				return err
			}
			if r.Kind == "item" && (r.Type == "runtime_context" || r.Type == "turn_effort" || r.Type == "model_call") {
				data, err := fxPiece(dir, r.Data)
				if err != nil {
					return err
				}
				return emit(*r.TS, r.Type, data)
			}
			return nil
		}
		_, _, err := projectFXTurns(dir, summary.ID, visit, func(r fxRecord, kind string, data json.RawMessage) error {
			return emit(*r.TS, kind, data)
		})
		return err
	})
	if err != nil {
		return err
	}
	if len(state.TurnSeals) != summary.Turns {
		return ErrInvalidSessionFormat
	}
	if len(pendingInputs) > 0 {
		return errors.New("gx cannot import queued fx input yet")
	}
	if state.SavedPermissions != nil {
		state.SavedPermissions.AfterMessages = len(state.Messages)
	}
	title := summary.Title
	if title == "" {
		title = "Untitled session"
	}
	return s.saveWithSummary(state, time.UnixMilli(summary.Updated).UnixNano(), &displaySummary{Created: summary.Created, Title: title, Turns: len(state.TurnSeals)})
}
