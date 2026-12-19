package session

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
)

// Large fx items live in files named by the SHA-256 of their JSON payload.
func fxPiece(dir string, data json.RawMessage) (json.RawMessage, error) {
	const prefix = `{"$blob":"`
	if !bytes.HasPrefix(data, []byte(prefix)) {
		return data, nil
	}
	if len(data) != len(prefix)+64+2 || !bytes.HasSuffix(data, []byte(`"}`)) {
		return nil, ErrInvalidSessionFormat
	}
	id := string(data[len(prefix) : len(data)-2])
	raw, err := readFXBlob(dir, id, 512<<20)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrInvalidSessionFormat
	}
	return raw, err
}

func readFXBlob(dir, id string, limit int64) ([]byte, error) {
	digest, err := hex.DecodeString(id)
	if err != nil || len(digest) != sha256.Size || hex.EncodeToString(digest) != id {
		return nil, ErrInvalidSessionFormat
	}
	base := filepath.Join(dir, "blobs")
	if err := checkStoreDirectory(base); err != nil {
		return nil, err
	}
	f, err := openSnapshotFile(filepath.Join(base, id))
	if err != nil {
		return nil, err
	}
	defer f.Close()

	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	actual := sha256.Sum256(raw)
	if int64(len(raw)) > limit || !bytes.Equal(digest, actual[:]) {
		return nil, ErrInvalidSessionFormat
	}
	return raw, nil
}

func inspectFXJournal(dir, id string, tail int) (Detail, error) {
	return inspectFXJournalRole(dir, id, tail, true)
}

func inspectFXJournalRole(dir, id string, tail int, wantRoot bool) (Detail, error) {
	return (fxJournalView{dir: dir}).inspect(id, tail, wantRoot)
}

func (v fxJournalView) inspect(id string, tail int, wantRoot bool) (Detail, error) {
	result := Detail{Kind: "session_detail", ID: id, History: []InspectTurn{}}
	apply := fxDetailEvents(&result, "log.jsonl")
	var head *InspectTurn
	var running InspectStep
	represented := make(map[string]bool)
	summary, root, err := v.projectTurns(id, nil, func(r fxRecord, kind string, data json.RawMessage) error {
		if kind == "fx_extend_user" {
			n := len(result.History)
			// Compactions between attempts stay ahead of the joined turn.
			for n > 0 && result.History[n-1].CompactedSummary != nil {
				n--
			}
			if n == 0 || result.History[n-1].Kind != "interrupted" {
				return ErrInvalidSessionFormat
			}
			saved := result.History[n-1]
			head = &saved
			result.History = slices.Delete(result.History, n-1, n)
			kind = "user"
		}
		switch kind {
		case "fx_compacted":
			var saved struct {
				Summary  *string         `json:"summary"`
				Removed  *uint64         `json:"removed_turn_count"`
				Count    *uint64         `json:"compaction_count"`
				From     *uint64         `json:"keep_from_turn"`
				Steps    json.RawMessage `json:"keep_tool_steps"`
				Steering json.RawMessage `json:"keep_steering"`
			}
			decoder := json.NewDecoder(bytes.NewReader(data))
			decoder.DisallowUnknownFields()
			if decoder.Decode(&saved) != nil || saved.Summary == nil || saved.Removed == nil || saved.Count == nil {
				return ErrInvalidSessionFormat
			}
			for _, cut := range []json.RawMessage{saved.Steps, saved.Steering} {
				var n *uint64
				if cut != nil && (json.Unmarshal(cut, &n) != nil || n == nil) {
					return ErrInvalidSessionFormat
				}
			}
			result.History = append(result.History, InspectTurn{Kind: "compacted_summary", CompactedSummary: &CompactedSummary{Summary: *saved.Summary}})
			return nil
		case "user":
			running = InspectStep{}
			clear(represented)
		case "assistant_running":
			var reply struct{ Text *string }
			if json.Unmarshal(data, &reply) != nil || reply.Text == nil {
				return ErrInvalidSessionFormat
			}
			running.Assistant = reply.Text
			return nil
		case "tool_running":
			if !running.addLegacyCall(data) {
				return ErrInvalidSessionFormat
			}
			return nil
		case "assistant":
			running.Assistant = nil
		case "tool_call":
			var call struct {
				ID string `json:"call_id"`
			}
			if json.Unmarshal(data, &call) != nil {
				return ErrInvalidSessionFormat
			}
			represented[call.ID] = true
		}
		n := len(result.History)
		if err := apply(int(r.Seq), kind, data); err != nil {
			return err
		}
		if r.Type == "interruption" && len(result.History) > n {
			result.History[n].CancellationOrigin = ""
		}
		if r.Kind == "turn_interrupted" && kind == "interrupted" && len(result.History) > n {
			appendFXRunningStep(&result.History[n], running, represented)
		}
		if head != nil && len(result.History) > n {
			joinFXDetail(*head, &result.History[n])
			head = nil
		}
		return nil
	})
	if err != nil {
		return Detail{}, err
	}
	if root != wantRoot {
		return Detail{}, os.ErrNotExist
	}
	result.Created, result.Updated, result.Language = summary.Created, summary.Updated, summary.Language
	if result.Language == "" {
		result.Language = "und"
	}
	// Archive counts follow logical turns, including joins across compactions.
	count := 0
	for i, turn := range result.History {
		if summary := turn.CompactedSummary; summary != nil {
			summary.Removed = i - count
			count++
			summary.Compactions = count
		}
	}
	result.trimHistory(tail)
	return result, nil
}

func projectFXTurns(dir, id string, observe func(fxRecord) error, apply func(fxRecord, string, json.RawMessage) error) (Summary, bool, error) {
	return (fxJournalView{dir: dir}).projectTurns(id, observe, apply)
}

func (v fxJournalView) projectTurns(id string, observe func(fxRecord) error, apply func(fxRecord, string, json.RawMessage) error) (Summary, bool, error) {
	dir := v.dir
	var preferences, permissions json.RawMessage
	var crashes uint8
	var open uint64
	var hasUser, hasItem, closing, yielded, cleanRecord bool
	var empty int
	var end string
	resume := func(r fxRecord) error {
		if yielded {
			return apply(r, "fx_resume_yielded", json.RawMessage(strconv.Itoa(int(crashes))))
		}
		if closing || cleanRecord || r.Reason == "closed" {
			return apply(r, "fx_resume_closed", json.RawMessage(strconv.Itoa(int(crashes))))
		}
		return apply(r, "fx_resume_turn", json.RawMessage(strconv.Itoa(int(crashes))))
	}

	summary, root, err := v.readConversation(id, observe != nil, func(r fxRecord, turn *fxLogTurn) error {
		if r.Kind == "session_created" {
			return nil
		}
		if r.Kind == "item" && (r.Type == "turn_continued" || r.Type == "superseded") {
			return nil
		}

		if observe != nil {
			if err := observe(r); err != nil {
				return err
			}
		}
		switch r.Kind {
		case "set":
			switch r.Key {
			case "prefs":
				preferences = r.Value
			case "permissions":
				permissions = r.Value
			}
		case "snapshot":
			var saved struct{ Prefs, Permissions json.RawMessage }
			if json.Unmarshal(r.State, &saved) != nil {
				return ErrInvalidSessionFormat
			}
			preferences, permissions = saved.Prefs, saved.Permissions
		case "turn_started":
			if open != 0 || r.Turn == 0 {
				return ErrInvalidSessionFormat
			}
			crashes = turn.crashes
			open = r.Turn
			hasUser, hasItem, closing, yielded, cleanRecord = false, false, false, false, false
		case "item":
			hasItem = true
			if open == 0 || open != r.Turn {
				return ErrInvalidSessionFormat
			}
			if r.Type != "model_recovery" && r.Type != "turn_closing" {
				yielded = r.Type == "turn_yielded"
			}
			switch r.Type {
			case "recovery":
				if observe != nil {
					data, err := fxPiece(dir, r.Data)
					if err != nil {
						return err
					}
					cleanRecord = fxClosedCleanly(data)
				}
			case "turn_closing":
				closing = true
			case "file_review":
				if data, err := fxPiece(dir, r.Data); err == nil {
					return apply(r, r.Type, data)
				}
				return nil
			case "user", "assistant", "tool_call", "tool_result", "steering", "tool_running", "assistant_running":
				data, err := fxPiece(dir, r.Data)
				if err != nil {
					return err
				}
				if r.Type == "tool_result" {
					// fx stores presentation in separate items. Inline fields bypass the
					// item validation and make the result piece unreadable to fx.
					var fields struct {
						Started json.RawMessage `json:"subagent_started"`
						Opened  json.RawMessage `json:"opened_record"`
						Display json.RawMessage `json:"display_output"`
					}
					if json.Unmarshal(data, &fields) != nil || fields.Started != nil || fields.Opened != nil || fields.Display != nil {
						return ErrInvalidSessionFormat
					}
				}
				if r.Type == "user" {
					hasUser = true
					if turn.join {
						return apply(r, "fx_extend_user", data)
					}
				}
				return apply(r, r.Type, data)
			case "turn_end", "interruption":
				data, err := fxPiece(dir, r.Data)
				if err != nil {
					return err
				}
				if end != "" {
					return ErrInvalidSessionFormat
				}
				end = r.Type
				kind := "turn_completed"
				if end == "interruption" {
					if !validFXInterruption(data) {
						return ErrInvalidSessionFormat
					}
					kind = "interrupted"
					if observe != nil {
						kind = "fx_interruption_piece"
					}
				}
				return apply(r, kind, data)
			}
		case "turn_committed", "turn_interrupted":
			if open == 0 || r.Turn != open {
				return ErrInvalidSessionFormat
			}
			open = 0
			previous := end
			end = ""
			if r.Kind == "turn_interrupted" {
				switch r.Reason {
				case "cancel", "failed", "closed", "crash":
				default:
					return ErrInvalidSessionFormat
				}
			}
			if previous != "" {
				return nil
			}
			if r.Kind == "turn_committed" && !hasItem {
				// A journal turn can settle child work without adding any
				// conversation items. Its roster events still reach observe.
				empty++
				return nil
			}
			if r.Kind != "turn_interrupted" {
				return ErrInvalidSessionFormat
			}
			if !hasUser {
				empty++
				return nil
			}
			// The source may resume an unfinished request after a crash or close.
			// Fork and recovery read a pinned prefix and finish its last turn.
			if observe != nil && (!v.bounded || turn.extended) && (r.Reason == "crash" || r.Reason == "closed") {
				return resume(r)
			}
			kind := "interrupted"
			if observe != nil {
				kind = "fx_interrupted"
			}
			data := json.RawMessage(`{"files":[]}`)
			if r.Reason == "failed" {
				data = json.RawMessage(`{"files":[],"terminal_reason":"failed"}`)
			}
			return apply(r, kind, data)
		case "compacted":
			return apply(r, "fx_compacted", r.Data)
		}
		return nil
	})
	// Full inspection needs the latest preferences. A fork or recovery
	// can end at a verified turn before the converter wrote them.
	if err == nil && observe == nil && !v.bounded {
		_, err = restoreFXPreferences(&snapshot{}, preferences, !root)
		if err == nil && permissions != nil {
			_, err = parseFXPermissions(permissions)
		}
	}
	summary.Turns -= empty
	if err == nil && open != 0 {
		if end != "" {
			summary.Turns++
		} else if observe != nil && hasUser {
			summary.Turns++
			stamp := summary.Updated
			err = resume(fxRecord{Turn: open, TS: &stamp})
		}
	}
	return summary, root, err
}

func joinFXDetail(head InspectTurn, tail *InspectTurn) {
	if tail.User.workID != "" {
		head.User.workID = tail.User.workID
	}
	tail.User = head.User
	first, last := head.Execution, tail.Execution
	if first == nil {
		return
	}
	if last == nil {
		tail.Execution = first
		return
	}
	for i := range last.Steering {
		last.Steering[i].After += len(first.Steps)
	}
	last.Steps = append(first.Steps, last.Steps...)
	last.Steering = append(first.Steering, last.Steering...)
	last.Files = append(first.Files, last.Files...)
	last.hasContextNotes = first.hasContextNotes || last.hasContextNotes
	last.ModelCalls = append(first.ModelCalls, last.ModelCalls...)
	last.WorkspaceCaptures = append(first.WorkspaceCaptures, last.WorkspaceCaptures...)
}

// The v2 interruption piece carries its reason separately from the journal
// boundary. fx only accepts the fields in its persisted interruption schema.
func validFXInterruption(raw json.RawMessage) bool {
	origin := "turn"
	wire := struct {
		Reason   string
		Partial  *string `json:"partial_text"`
		Replay   *string `json:"command_replay_ref"`
		Size     *uint64 `json:"command_replay_bytes"`
		Artifact *string `json:"command_artifact_ref"`
		Files    json.RawMessage
		Summary  json.RawMessage `json:"turn_summary"`
		Origin   *string         `json:"cancellation_origin"`
	}{Origin: &origin}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	return d.Decode(&wire) == nil && (wire.Reason == "cancelled" || wire.Reason == "failed") && wire.Origin != nil && (*wire.Origin == "turn" || *wire.Origin == "compaction")
}

func appendFXRunningStep(turn *InspectTurn, running InspectStep, represented map[string]bool) {
	step := InspectStep{Assistant: running.Assistant}
	for _, call := range running.Calls {
		if !represented[call.ID] {
			step.Calls = append(step.Calls, call)
			step.Results = append(step.Results, fxUnfinishedResult(call))
		}
	}
	if len(step.Calls) == 0 {
		return
	}
	if turn.Execution == nil {
		turn.Execution = &TurnExecution{SchemaVersion: 3, Steering: []InspectSteering{}, Files: []FileEvidence{}}
	}
	turn.Execution.Steps = append(turn.Execution.Steps, step)
}
