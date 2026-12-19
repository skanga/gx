package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"

	"gx/internal/model"
)

var (
	ErrInvalidSessionFormat = errors.New("record is corrupt; run `gx doctor` for recovery guidance")
	ErrRecoveryNotNeeded    = errors.New("recovery was refused because the session has a valid commit boundary; resume it normally")
	ErrRecoveryBoundary     = errors.New("no exact trustworthy recovery boundary was found; the source was left unchanged")
	ErrUnsafeRecoveryPath   = errors.New("durable session storage is unsafe or does not support required private permissions")
)

const RecoveryWithUnverifiedArtifacts = "recovered_with_unverified_artifacts"

type RecoveryResult struct {
	Kind                   string `json:"kind"`
	SourceID               string `json:"source_id"`
	RecoveredID            string `json:"recovered_id"`
	Status                 string `json:"status"`
	Turns                  int    `json:"history_turns"`
	PermissionRulesDropped bool   `json:"permission_rules_dropped"`
}

// Recover publishes a new session, reading one generation of the source
// without taking over its writer or invoking its pending operations.
func Recover(root, repo, id string) (RecoveryResult, error) {
	var result RecoveryResult
	f, err := openSnapshot(root, repo, id)
	if errors.Is(err, os.ErrNotExist) && validID(id) {
		return recoverLegacy(root, id)
	}
	if err != nil {
		return result, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return result, err
	}
	path := f.Name()
	entry, err := os.Lstat(path)
	if err != nil {
		return result, err
	}
	if !entry.Mode().IsRegular() || !os.SameFile(entry, info) {
		return result, ErrUnsafeRecoveryPath
	}
	for _, name := range []string{path, filepath.Dir(path), filepath.Dir(filepath.Dir(path))} {
		stat, err := os.Lstat(name)
		if err != nil {
			return result, err
		}
		if stat.Mode()&os.ModeSymlink != 0 || runtime.GOOS != "windows" && stat.Mode().Perm()&0022 != 0 {
			return result, ErrUnsafeRecoveryPath
		}
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return result, err
	}
	var rules recoveryPermissions
	var outputs json.RawMessage
	state, complete, err := recoverySnapshot(data, &rules, &outputs)
	if err == nil && state.Version > 1 {
		return result, ErrUnsupportedVersion
	}
	if err != nil || state.Version != 1 || !filepath.IsAbs(state.Repository) || repositoryKey(state.Repository) != filepath.Base(filepath.Dir(path)) {
		return result, ErrRecoveryBoundary
	}

	// New snapshots carry independent checksums for each finished turn.
	// A readable but modified turn is damage, as is a missing tool ledger.
	turns, _ := state.verifiedTurns()
	if len(state.TurnSeals) > 0 {
		state.TurnSeals = state.TurnSeals[:turns]
	} else {
		// Older snapshots have no checksum. Derive candidate boundaries
		// from the readable messages and verify their saved tool results.
		state.Interrupted = complete && state.Interrupted
		state.sealFinishedTurns()
	}
	for len(state.TurnSeals) > 0 {
		last := state.TurnSeals[len(state.TurnSeals)-1]
		end := last.End
		state.Messages = state.Messages[:end]
		state.trimFinishedCheckpoints(end)
		if validateCheckpoints(state) == nil && recoveryLedger(&state) {
			state.Interrupted = last.Interrupted
			break
		}
		state.TurnSeals = state.TurnSeals[:len(state.TurnSeals)-1]
	}
	turns = len(state.TurnSeals)
	if turns == 0 {
		return result, ErrRecoveryBoundary
	}
	if state.Title == "" && state.Summary != nil {
		state.Title = state.Summary.Title
	}
	dropped := !rules.restore(&state)
	state.trimPermissionHistory(len(state.Messages))
	state.Children = nil
	state.ChildOrder = nil
	state.ClosedChildren = nil
	state.UserClosedChildren = nil
	state.preserveShellOwners(id)
	state.rebindForkSeals(nil)
	state.Summary = nil
	state.Language = ""
	state.ActiveAt = 0
	state.Workspace = ""
	dst, err := newSavedCopy(root, state.Repository)
	if err != nil {
		return result, err
	}
	defer dst.Close()
	filesComplete, err := dst.copySessionArtifacts(root, id, &state)
	if err != nil {
		return result, err
	}
	if !state.restoreDetachedOutputs(dst.canonicalProfile, outputs) {
		filesComplete = false
	}
	if err = dst.save(state); err != nil {
		return result, err
	}
	status := "recovered"
	if !filesComplete {
		status = RecoveryWithUnverifiedArtifacts
	}
	return RecoveryResult{Kind: "session_recovery", SourceID: id, RecoveredID: dst.ID(), Status: status, Turns: dst.state.restoredHistoryLen(), PermissionRulesDropped: dropped}, nil
}

// Decode finished array entries independently. A cut through the next entry
// cannot contribute a partial message, result or edit to the recovered copy.
func readRecoveryArray[T any](dec *json.Decoder, dst *[]T) error {
	start, err := dec.Token()
	if err != nil || start == nil {
		return err
	}
	if start != json.Delim('[') {
		return ErrRecoveryBoundary
	}
	for dec.More() {
		var item T
		if err := dec.Decode(&item); err != nil {
			return err
		}
		*dst = append(*dst, item)
	}
	_, err = dec.Token()
	return err
}

// Read the two permission fields independently of the sealed conversation.
// Install them together or discard both. Falling back to an earlier generation
// could restore an allowance that was revoked in the damaged generation.
type recoveryPermissions struct{ history, current json.RawMessage }

func (r recoveryPermissions) restore(state *snapshot) bool {
	var candidate snapshot
	if len(r.history) > 0 && (json.Unmarshal(r.history, &candidate.PermissionHistory) != nil || candidate.PermissionHistory == nil) {
		return false
	}
	if len(r.current) > 0 && (json.Unmarshal(r.current, &candidate.SavedPermissions) != nil || candidate.SavedPermissions == nil) {
		return false
	}
	if !candidate.validPermissionHistory() {
		return false
	}
	state.SavedPermissions, state.PermissionHistory = candidate.SavedPermissions, candidate.PermissionHistory
	return true
}

func recoverySnapshot(data []byte, rules *recoveryPermissions, outputs *json.RawMessage) (snapshot, bool, error) {
	var s snapshot
	d := json.NewDecoder(bytes.NewReader(data))
	start, err := d.Token()
	if err != nil || start != json.Delim('{') {
		return s, false, ErrRecoveryBoundary
	}
	seen := map[string]bool{}
	fields := map[string]any{"Workspace": &s.Workspace, "Version": &s.Version, "Repository": &s.Repository, "Summary": &s.Summary, "Title": &s.Title, "ActiveAt": &s.ActiveAt, "Model": &s.Model, "Interrupted": &s.Interrupted, "Fast": &s.Fast, "FastBinding": &s.FastBinding, "Ultrafast": &s.Ultrafast, "Effort": &s.Effort, "Language": &s.Language}
	for d.More() {
		key, err := d.Token()
		if err != nil {
			break
		}
		name, ok := key.(string)
		if !ok || seen[name] {
			return s, false, ErrRecoveryBoundary
		}
		seen[name] = true
		switch name {
		case "RecoveredOutputs":
			err = d.Decode(outputs)
		case "MovedWebArtifacts":
			var raw json.RawMessage
			if err = d.Decode(&raw); err == nil {
				if json.Unmarshal(raw, &s.MovedWebArtifacts) != nil {
					s.MovedWebArtifacts = nil
				}
			}
		case "PermissionHistory":
			err = d.Decode(&rules.history)
		case "CommandPermissions":
			err = d.Decode(&rules.current)
		case "TurnSeals":
			err = readRecoveryArray(d, &s.TurnSeals)
		case "Messages":
			err = readRecoveryArray(d, &s.Messages)
		case "Operations":
			err = readRecoveryArray(d, &s.Operations)
		case "Checkpoints":
			err = readRecoveryArray(d, &s.Checkpoints)
		default:
			if dst := fields[name]; dst != nil {
				err = d.Decode(dst)
			} else {
				var unused json.RawMessage
				err = d.Decode(&unused)
			}
		}
		if err != nil {
			if name != "Messages" && name != "Operations" {
				return s, false, ErrRecoveryBoundary
			}
			return s, false, nil
		}
	}
	if token, err := d.Token(); err != nil || token != json.Delim('}') {
		return s, false, nil
	}
	if _, err := d.Token(); err != io.EOF {
		return s, false, nil
	}
	return s, true, nil
}

// A retained tool response must match both the call and its saved operation.
// This preserves output handles and edit history without inventing results.
func recoveryLedger(s *snapshot) bool {
	ops := map[string]Operation{}
	for _, op := range s.Operations {
		if _, dup := ops[op.Call.ID]; dup || (op.Legacy != nil && op.Legacy.ResultMetadata == nil) {
			return false
		}
		ops[op.Call.ID] = op
	}
	calls := map[string]bool{}
	pending := map[string]model.Call{}
	var kept []Operation
	inTurn := false
	for _, m := range s.Messages {
		switch m.Role {
		case "user":
			if len(pending) > 0 {
				return false
			}
			inTurn = true
		case "steering", model.SummaryRequestRole, model.HookContextRole, model.StopContinuationRole:
			if !inTurn || len(pending) > 0 {
				return false
			}
		case "assistant":
			if !inTurn || len(pending) > 0 {
				return false
			}
			for _, c := range m.Calls {
				if c.ID == "" || c.Name == "" || calls[c.ID] {
					return false
				}
				calls[c.ID] = true
				pending[c.ID] = c
			}
			if m.EndsTurn() {
				inTurn = false
			}
		case "tool":
			c, found := pending[m.ToolCallID]
			op, ok := ops[m.ToolCallID]
			if !found || !ok || op.Call != c || op.Status == "" || op.Status == "started" || op.modelOutput() != m.Content {
				return false
			}
			kept = append(kept, op)
			delete(pending, c.ID)
		default:
			return false
		}
	}
	if len(pending) != 0 {
		return false
	}
	s.Operations = kept
	return true
}
