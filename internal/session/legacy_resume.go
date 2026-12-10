package session

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"time"

	"gx/internal/filelock"
	"gx/internal/jsonwire"
	"gx/internal/model"
)

var legacySessionName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func openLegacyConversation(root, repo, id string, rebind bool) (*Session, error) {
	base, err := sessionCatalogDir(root)
	if err != nil {
		return nil, err
	}
	v2 := filepath.Join(base, "v2")
	if err := checkStoreDirectory(v2); err != nil {
		return nil, err
	}
	journal := filepath.Join(v2, id)
	if _, err := os.Lstat(journal); err == nil {
		return openFXConversation(root, repo, id, journal, rebind)
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	s, _, err := openV1Conversation(root, repo, id, filepath.Join(base, id), rebind, nil)
	return s, err
}

func openV1Conversation(root, repo, id, source string, rebind bool, report *ConversionReport) (*Session, bool, error) {
	fresh := false
	if err := checkLegacyMemberDir(source); err != nil {
		return nil, false, err
	}
	meta, err := readLegacyHeader(source, id)
	if err != nil {
		return nil, false, err
	}
	if meta.Child || (!rebind && !sameWorkspace(repo, meta.Workspace)) {
		return nil, false, os.ErrNotExist
	}
	if !filepath.IsAbs(meta.Origin) || !filepath.IsAbs(meta.Workspace) {
		return nil, false, ErrInvalidSessionFormat
	}
	dir, err := sessionDir(root, meta.Origin)
	if err != nil {
		return nil, false, err
	}
	if err = ensureDir(dir); err != nil {
		return nil, false, err
	}
	s, err := lockSession(dir, repo, id)
	if err != nil {
		return nil, false, err
	}
	if err = s.load(repo, rebind); errors.Is(err, os.ErrNotExist) {
		// A racing conversion can publish the snapshot before we take its lock.
		if _, e := os.Lstat(s.path); errors.Is(e, os.ErrNotExist) {
			family := legacyFamilyImport{root: id, bulk: report != nil}
			defer family.close()
			err = s.importLegacy(source, repo, id, rebind, nil, &family)
			fresh = err == nil
			if fresh && report != nil {
				report.LeftOut = append(report.LeftOut, family.leftOut...)
			}
		}
	}
	if err != nil {
		s.Close()
		return nil, false, err
	}
	return s, fresh, nil
}

func (family *legacyFamilyImport) lockMember(dir string) error {
	lockPath := filepath.Join(dir, "session.lock")
	info, err := os.Lstat(lockPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if info != nil && !info.Mode().IsRegular() {
		return ErrUnsafeRecoveryPath
	}
	lock, err := filelock.Try(lockPath)
	if err != nil {
		return err
	}
	family.locks = append(family.locks, lock)
	return nil
}

func (m legacyHeader) initialSnapshot(repo string) snapshot {
	state := snapshot{Version: 1, Repository: m.Origin, Workspace: repo, Title: m.Title, Language: m.Language, Effort: m.Effort, Fast: m.Fast, Ultrafast: m.Ultrafast}
	if m.Model != "" {
		connection := string(m.Provider)
		if connection == "" {
			connection = "gateway"
		}
		state.Model = &modelPreference{Connection: connection, ID: m.Model}
	}
	if m.Version < 4 {
		state.ImportedUsage = &model.Usage{Input: m.TotalInput, Output: m.TotalOutput}
	}
	return state
}

func (s *Session) importLegacy(dir, repo, id string, rebind bool, child *legacyChild, family *legacyFamilyImport) error {
	if err := family.lockMember(dir); err != nil {
		return err
	}
	m, err := readLegacyHeader(dir, id)
	if err != nil {
		return err
	}
	if m.Child != (child != nil) || (!rebind && !sameWorkspace(repo, m.Workspace)) {
		return os.ErrNotExist
	}
	if filepath.Base(filepath.Dir(s.path)) != repositoryKey(m.Origin) {
		return ErrInvalidSessionFormat
	}

	state := m.initialSnapshot(repo)
	if m.Version == 4 {
		state.LegacyCleanupFingerprint = inspectLegacyCleanupSource(dir).fingerprint
	}
	var hasTerminal bool
	var children []legacyChild
	var savedRules *savedPermissionState
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			return err
		}
		if e.Name() == "terminal" && !info.IsDir() {
			family.omit(s.id, "terminal", "unreadable", "it can't be read")
			continue
		}
		if info.Mode()&os.ModeSymlink != 0 || (runtime.GOOS != "windows" && info.Mode().Perm()&0022 != 0) {
			return ErrUnsafeRecoveryPath
		}
		if m.Version == 3 {
			switch e.Name() {
			case "events.jsonl", "authority.json", "commit.lock", "commit." + m.generation + ".json", "checkpoint.json", "display.json":
				continue
			}
		}
		switch e.Name() {
		case "terminal":
			hasTerminal = info.IsDir()
		case "events.jsonl", "recovery.json":
			if m.Version < 4 {
				return ErrUnsupportedVersion
			}
		case "history-cache.bin", "session.json", "session.lock", "owner.live", "tool-results", "logs", "images", "artifacts":
		case "subagent":
			children, err = readLegacyChildren(filepath.Join(dir, e.Name()), id)
			if err != nil {
				return err
			}
		case "client":
			if err := restoreLegacyClient(filepath.Join(dir, e.Name()), &state); err != nil {
				return err
			}
		case "permissions.json":
			savedRules, err = readSavedPermissions(filepath.Join(dir, e.Name()))
			if err != nil {
				return err
			}
		default:
			return fmt.Errorf("legacy session contains %s, which gx cannot import yet", e.Name())
		}
	}
	if m.Version < 4 {
		// Inline history has no per-turn completion times. fx timestamps these
		// events at creation when converting them into a journal.
		created := max(m.Created, 0)
		read := func(emit legacyEventSink) error {
			return m.readInlineTurns(true, func(_ int64, kind string, data json.RawMessage) error { return emit(created, kind, data) })
		}
		m.Created, m.Updated = created, created
		if err := s.replayLegacyTurns(&state, fxArtifacts{dir: dir}, restoreLegacyImages, read); err != nil {
			return err
		}
	} else {
		f, err := openSnapshotFile(filepath.Join(dir, "events.jsonl"))
		if err != nil && !((family.bulk || child != nil) && errors.Is(err, os.ErrNotExist)) {
			return err
		}
		var journal io.Reader = strings.NewReader("")
		if f != nil {
			defer f.Close()
			journal = f
		}

		if err := s.readLegacyTurns(&state, dir, journal); err != nil {
			return err
		}
	}
	if err := (fxArtifacts{dir: dir}).restoreMovedRecords(&state); err != nil {
		return err
	}
	if family.bulk {
		if err := family.checkResultFiles(dir, id, state.Operations); err != nil {
			return err
		}
	}
	if state.LegacyCleanupFingerprint != "" {
		for _, op := range state.Operations {
			r := op.Legacy
			if r != nil && ((r.ResultMetadata != nil && r.Handle != "" && !r.HasBody) || (r.Replay != "" && r.ReplayFile == "")) {
				state.LegacyCleanupFingerprint = ""
				break
			}
		}
	}

	if savedRules != nil {
		savedRules.AfterMessages = len(state.Messages)
		state.SavedPermissions = savedRules
	}
	if child != nil {
		if err := child.setChildWork(&state); err != nil {
			return err
		}
	}
	if err := s.restoreLegacyChildren(dir, &state, children, family); err != nil {
		return err
	}
	if hasTerminal {
		if err := s.importLegacyTerminal(dir, family); err != nil {
			return err
		}
	}
	for _, file := range family.leftOut {
		if file.Member == id {
			state.LegacyOmittedFiles = append(state.LegacyOmittedFiles, file.File)
			state.LegacyCleanupFingerprint = ""
		}
	}
	// Converted journals start at creation and advance on recorded events.
	// One nanosecond represents epoch zero without marking the session unsaved.
	activity := max(time.UnixMilli(m.Created).UnixNano(), state.ActiveAt, 1)
	title := m.Title
	if m.Version == 3 {
		title = summarize(state, m.Created).Title
	}
	if title == "" {
		title = "Untitled session"
	}
	turns := len(state.TurnSeals)
	if turns == 0 && len(state.Checkpoints) > 0 {
		turns = 1
	}
	return s.saveWithSummary(state, activity, &displaySummary{Created: m.Created, Title: title, Turns: turns})
}

func (s *Session) readLegacyTurns(state *snapshot, dir string, f io.Reader) error {
	return s.replayLegacyJournal(state, dir, f, nil, false)
}

// A salvage scan records a boundary only after the frame and its effects have
// been validated. Replaying a cut must ignore checkpoints from the damaged suffix.
func (s *Session) replayLegacyJournal(state *snapshot, dir string, f io.Reader, boundary *int64, cut bool) error {
	return s.replayLegacyTurns(state, fxArtifacts{dir: dir}, restoreLegacyImages, func(emit legacyEventSink) error {
		reader := bufio.NewReader(f)
		var open bool
		var lastStamp, offset int64
		var firstCut int
		var workID string
		var coverage legacyFrameCoverage
		for seq := 1; ; seq++ {
			line, err := reader.ReadBytes('\n')
			if err == io.EOF {
				// v1 only commits newline-terminated frames. Its converter
				// closes the last complete open turn with a failed interruption.
				var recovery *legacyRecovery
				var err error
				if !cut {
					recovery, err = readLegacyRecovery(dir, uint64(seq-1))
				}
				if err != nil {
					return err
				}
				if recovery != nil && !open {
					// A finished journal wins, but fx still decodes a matching
					// checkpoint before accepting the conversion.
					return recovery.replay(lastStamp, "", func(int64, string, json.RawMessage) error { return nil })
				}
				if recovery != nil {
					// The checkpoint describes the whole open turn. Only the
					// operations and compactions from prior turns survive as-is.
					for _, cut := range state.Checkpoints[firstCut:] {
						if cut.End == len(state.Messages) {
							cut.FX.Steps, cut.FX.Steering = 0, 0
						}
					}
					if err := emit(lastStamp, "legacy_replace_open", nil); err != nil {
						return err
					}
					return recovery.replay(lastStamp, workID, emit)
				}
				if open {
					return emit(lastStamp, "interrupted", json.RawMessage(`{"reason":"failed"}`))
				}
				return nil
			}
			if err != nil {
				return err
			}
			var frame struct {
				Version *int `json:"schema_version"`
				Seq     *uint64
				Stamp   *int64 `json:"timestamp_ms"`
				Event   map[string]json.RawMessage
			}
			version := 3 // fx defaults an omitted schema_version to the current journal schema.
			frame.Version = &version
			if err := json.Unmarshal(line, &frame); err != nil {
				var syntax *json.SyntaxError
				if errors.As(err, &syntax) {
					return legacyFormatError(fmt.Sprintf("events.jsonl line %d is not valid JSON", seq))
				}
				return legacyFormatError(fmt.Sprintf("events.jsonl line %d is not a valid event", seq))
			}
			if frame.Version == nil || version < 1 || version > 3 || frame.Stamp == nil || *frame.Stamp < 0 || frame.Seq == nil || *frame.Seq == 0 || len(frame.Event) != 1 {
				return legacyFormatError(fmt.Sprintf("events.jsonl line %d is not a valid event", seq))
			}
			if data, ok := frame.Event["assistant"]; ok && version == 1 {
				var reply struct {
					Text   string
					Replay json.RawMessage `json:"provider_replay"`
				}
				if json.Unmarshal(data, &reply) != nil || reply.Text == "" || (len(reply.Replay) > 0 && string(reply.Replay) != "null") {
					return legacyFormatError(fmt.Sprintf("events.jsonl line %d is not a valid event", seq))
				}
			}
			if *frame.Seq != uint64(seq) {
				return legacyFormatError(fmt.Sprintf("events.jsonl line %d is out of order", seq))
			}
			for kind, data := range frame.Event {
				lastStamp = *frame.Stamp
				switch kind {
				case "user":
					open = true
					firstCut = len(state.Checkpoints)
					var user struct {
						Work string `json:"work_id"`
					}
					if err := json.Unmarshal(data, &user); err != nil {
						return err
					}
					workID = user.Work
				case "turn_completed", "interrupted":
					open = false
				case "context_checkpoint":
					if err := coverage.checkpoint(state, data); err != nil {
						return err
					}
				case "assistant", "tool_call", "tool_result", "steering":
				default:
					return fmt.Errorf("unsupported v1 conversation event %q: %w", kind, ErrInvalidSessionFormat)
				}
				if err := emit(*frame.Stamp, kind, data); err != nil {
					return err
				}
				coverage.observe(kind, data)
				offset += int64(len(line))
				if boundary != nil && (!open || kind == "context_checkpoint") {
					*boundary = offset
				}
			}
		}
	})
}

type legacyEventSink func(int64, string, json.RawMessage) error

func (s *Session) replayLegacyTurns(state *snapshot, artifacts fxArtifacts, restoreImages func(string, []legacyPromptImage) ([]model.Image, error), read func(legacyEventSink) error) error {
	var prompt, reply *model.Message
	var pendingReplay *fxReplay
	var checkpoints, replyRevision int
	var step, running InspectStep
	var messages []model.Message
	seenCalls := make(map[string]bool)
	var runtimeText string
	var cancelledCommand string
	var cancelledWait fxCallNote
	turnOps := len(state.Operations)
	finishStandalone := func() {
		reply.StandaloneResponse = true
		messages = append(messages, *reply)
		reply = nil
	}
	err := read(func(stamp int64, kind string, data json.RawMessage) error {
		stopped := kind == "fx_interrupted"
		fxPieceEnd := kind == "fx_interruption_piece"
		if stopped || fxPieceEnd {
			kind = "interrupted"
		}
		state.ActiveAt = max(state.ActiveAt, time.UnixMilli(stamp).UnixNano())
		// Tool-call IDs in the replay refer to the batch following the assistant item.
		hadReplay := pendingReplay != nil
		switch kind {
		case "assistant", "tool_result", "legacy_recovery_result", "legacy_archived_result", "context_checkpoint", "turn_completed", "fx_resume_turn", "fx_resume_closed", "fx_resume_yielded", "steering", "interrupted":
			if pendingReplay != nil {
				if kind != "interrupted" || len(step.Calls) == 0 {
					if err := pendingReplay.restore(reply, step.Calls, replyRevision); err != nil {
						return err
					}
				}
				pendingReplay = nil
			}
		}
		// fx closes an unmarked assistant step when the next assistant arrives
		// or the turn is interrupted. A signed reply also closes before steering.
		if reply != nil && len(step.Calls) == 0 && (kind == "assistant" || kind == "interrupted" || kind == "context_checkpoint" || kind == "steering" && hadReplay) {
			if reply.Content != "" || hadReplay {
				finishStandalone()
			} else {
				reply = nil
			}
		}

		switch kind {
		case "legacy_replace_open":
			if prompt == nil {
				return ErrInvalidSessionFormat
			}
			state.keepRecoveredOutputs(state.Operations[turnOps:])
			for _, op := range state.Operations[turnOps:] {
				delete(seenCalls, op.Call.ID)
			}
			for _, c := range step.Calls {
				delete(seenCalls, c.ID)
			}
			state.Operations = state.Operations[:turnOps]
			prompt, reply, messages, pendingReplay = nil, nil, nil, nil
			step = InspectStep{}
		case "author":
			if prompt == nil {
				return ErrInvalidSessionFormat
			}
			var by string
			known := jsonwire.Valid(data) && decodeFXFields(data, map[string]any{"by": &by})
			prompt.ChildMail = !known || (by != "parent" && by != "user")
		case "child_report":
			if n := len(messages); n > 0 && messages[n-1].Role == "steering" {
				var key fxWorkKey
				if jsonwire.Valid(data) && decodeFXFields(data, map[string]any{"child": &key.Child, "work_id": &key.Work}) && key.Child != "" && key.Work != "" {
					messages[n-1].ChildMail = true
				}
			}
		case "context_checkpoint":
			if len(step.Calls) != 0 {
				return ErrInvalidSessionFormat
			}
			checkpoints++
		case "legacy_inline_compaction":
			var summary CompactedSummary
			if prompt != nil || json.Unmarshal(data, &summary) != nil {
				return ErrInvalidSessionFormat
			}
			cut := Checkpoint{End: len(state.Messages), Notes: summary.Summary, Folded: true, FX: &fxCheckpoint{ArchiveAfter: len(state.TurnSeals)}}
			if err := cut.restoreFXReplay(); err != nil {
				return err
			}
			state.Checkpoints = append(state.Checkpoints, cut)
			checkpoints++
		case "fx_compacted":
			checkpoints++
		case "fx_resume_turn", "fx_resume_closed", "fx_resume_yielded":
			if prompt == nil {
				return ErrInvalidSessionFormat
			}
			if err := json.Unmarshal(data, &state.TurnCrashes); err != nil {
				return err
			}
			resumeFXTurn(state, prompt, reply, messages, step, running, seenCalls, kind == "fx_resume_turn")
			state.TurnYielded = kind == "fx_resume_yielded"
			prompt, reply, messages = nil, nil, nil
			step = InspectStep{}

		case "fx_extend_user":
			cancelledCommand, cancelledWait = "", fxCallNote{}
			if state.SuspendedSystem == nil || prompt != nil {
				return ErrInvalidSessionFormat
			}
			start := 0
			if n := len(state.TurnSeals); n > 0 {
				start = state.TurnSeals[n-1].End
			}
			if start >= len(state.Messages) || state.Messages[start].Role != "user" {
				return ErrInvalidSessionFormat
			}
			saved := state.Messages[start]
			var later TurnUser
			if json.Unmarshal(data, &later) != nil {
				return ErrInvalidSessionFormat
			}
			if later.workID != "" {
				saved.ChildWorkID = later.workID
			}
			prompt = &saved
			messages = append([]model.Message(nil), state.Messages[start+1:]...)
			state.Messages = state.Messages[:start]
			state.SuspendedSystem = nil
			state.TurnRunning = false
			state.TurnCrashes = 0
			running = InspectStep{}
		case "file_review":
			if review := readFXFileReview(data); review != nil && prompt != nil {
				for i := len(state.Operations) - 1; i >= turnOps; i-- {
					op := &state.Operations[i]
					if op.Call.ID == review.CallID && op.Legacy != nil {
						review.attach(&op.Legacy.InspectResult)
						break
					}
				}
			}
		case "subagent_started", "opened_record", "tool_display_output":
			note, ok := readFXCallNote(kind, data)
			if ok && prompt != nil {
				note.attachResult(kind, state.Operations[turnOps:])
			}
		case "cancelled_command", "cancelled_wait":
			note, ok := readFXCallNote(kind, data)
			if ok && prompt != nil {
				if kind == "cancelled_command" {
					cancelledCommand = note.CallID
				} else {
					cancelledWait = note
				}
			}
		case "user":
			cancelledCommand, cancelledWait = "", fxCallNote{}
			state.TurnCrashes = 0
			if state.SuspendedSystem != nil {
				state.Interrupted = true
				state.TurnRunning = false
				state.SuspendedSystem = nil
				state.sealFinishedTurns()
				turnOps = len(state.Operations)
			}
			var user struct {
				Text   *string
				Images []legacyPromptImage
				Work   *string `json:"work_id"`
			}
			if prompt != nil || json.Unmarshal(data, &user) != nil || user.Text == nil {
				return ErrInvalidSessionFormat
			}
			var work string
			if user.Work != nil {
				work = *user.Work
				if work == "" || !validFXWorkID(work) {
					return ErrInvalidSessionFormat
				}
			}
			images, err := restoreImages(artifacts.dir, user.Images)
			if err != nil {
				return err
			}
			running = InspectStep{}
			prompt = &model.Message{Role: "user", Content: *user.Text, ChildWorkID: work, SentAtMS: stamp, Images: images}
		case "context_note":
			var note struct {
				Text    *string
				Sources []model.NoteSource
			}
			if prompt == nil || json.Unmarshal(data, &note) != nil || note.Text == nil || len(step.Calls) != 0 {
				return ErrInvalidSessionFormat
			}
			owner := prompt
			// fx records the completed tool-step count. Notes at that boundary
			// precede steering received after the same step.
			for i := len(messages) - 1; i >= 0; i-- {
				if messages[i].Role != "steering" {
					owner = &messages[i]
					break
				}
			}
			if note.Sources == nil {
				note.Sources = []model.NoteSource{}
			}
			owner.BoundaryNotes = append(owner.BoundaryNotes, model.BoundaryNote{Text: *note.Text, Sources: note.Sources})
		case "toolbox_menu":
			menu, err := readToolboxMenu(data)
			if prompt == nil || err != nil || menu == nil {
				return ErrInvalidSessionFormat
			}
			prompt.ToolboxMenu = menu
		case "toolbox_noted":
			var noted *model.ToolboxNoted
			if prompt == nil || readToolboxRecord(data, "entries_hash compaction_count", &noted) != nil || noted == nil {
				return ErrInvalidSessionFormat
			}
			prompt.ToolboxNoted = noted
		case "runtime_context":
			var v struct{ Messages []string }
			if prompt == nil || json.Unmarshal(data, &v) != nil || v.Messages == nil {
				return ErrInvalidSessionFormat
			}
			current := strings.Join(v.Messages, "\n\n")
			if runtimeText == "" {
				prompt.RuntimeBase = current
				prompt.RuntimeBlocks = v.Messages
			} else if runtimeText != current {
				prompt.RuntimeUpdate = current
			}
			runtimeText = current
		case "turn_effort":
			var v struct{ Effort, Update string }
			if prompt == nil || json.Unmarshal(data, &v) != nil {
				return ErrInvalidSessionFormat
			}
			prompt.TurnEffort, prompt.EffortUpdate = v.Effort, v.Update
		case "model_call":
			var record model.CallRecord
			if prompt == nil || json.Unmarshal(data, &record) != nil || record.Purpose == "" {
				return ErrInvalidSessionFormat
			}
			prompt.ModelCalls = append(prompt.ModelCalls, record)
		case "steering":
			var v struct{ Text *string }
			if prompt == nil || len(step.Calls) != 0 || json.Unmarshal(data, &v) != nil || v.Text == nil {
				return ErrInvalidSessionFormat
			}
			steering := model.Message{Role: "steering", Content: *v.Text, SentAtMS: stamp}
			if reply != nil {
				previous := prompt
				if len(messages) > 0 {
					previous = &messages[len(messages)-1]
				}
				previous.InterruptedReply = reply.Content
				reply = nil
			}
			messages = append(messages, steering)
		case "assistant":
			running.Assistant = nil
			var answer struct {
				Text       *string
				Replay     *fxReplay `json:"provider_replay"`
				Standalone bool      `json:"standalone_response"`
			}
			if prompt == nil || reply != nil || len(step.Calls) > 0 || json.Unmarshal(data, &answer) != nil || answer.Text == nil {
				return ErrInvalidSessionFormat
			}
			pendingReplay, replyRevision = answer.Replay, checkpoints
			reply = &model.Message{Role: "assistant", Content: *answer.Text}
			if answer.Standalone {
				if pendingReplay != nil {
					if err := pendingReplay.restore(reply, nil, replyRevision); err != nil {
						return err
					}
					pendingReplay = nil
				}
				finishStandalone()
			}

		case "tool_running":
			if prompt == nil || !running.addLegacyCall(data) {
				return ErrInvalidSessionFormat
			}
		case "assistant_running":
			var v struct{ Text *string }
			if prompt == nil || json.Unmarshal(data, &v) != nil || v.Text == nil {
				return ErrInvalidSessionFormat
			}
			running.Assistant = v.Text
		case "tool_call":
			if prompt == nil || !step.addLegacyCall(data) {
				return ErrInvalidSessionFormat
			}
			id := step.Calls[len(step.Calls)-1].ID
			if seenCalls[id] {
				return ErrInvalidSessionFormat
			}
			seenCalls[id] = true
		case "tool_result", "legacy_recovery_result", "legacy_archived_result":
			if !step.addLegacyResult(data) {
				return ErrInvalidSessionFormat
			}
			result := step.Results[len(step.Results)-1]
			var extra struct {
				Image  *string `json:"tool_image_handle"`
				Replay string  `json:"command_replay_ref"`
			}
			if err := json.Unmarshal(data, &extra); err != nil {
				return err
			}
			call := step.Calls[0]
			for _, c := range step.Calls {
				if c.ID == result.ID {
					call = c
					break
				}
			}
			var body *string
			var images json.RawMessage
			if kind == "legacy_recovery_result" || kind == "legacy_archived_result" {
				var saved struct {
					Body   *string
					Images json.RawMessage
				}
				if err := json.Unmarshal(data, &saved); err != nil {
					return err
				}
				body, images = saved.Body, saved.Images
			}
			op, msg, err := importLegacyResult(artifacts, call, result, len(step.Results)-1, extra.Replay, body)
			if err != nil {
				return err
			}
			if kind == "legacy_archived_result" {
				if body != nil {
					op.Legacy.Handle = legacyInlineHandle(call.ID, call.Name, *body)
					op.Legacy.Truncated = true
				}
				msg.Content = op.modelOutput()
				op.Legacy.Output = msg.Content
			}
			if images != nil {
				if _, err := decodeToolImages("", images); err != nil {
					return err
				}
				msg.ToolImageHandle, err = s.storeToolImagePack(images)
				if err != nil {
					return err
				}
			} else if extra.Image != nil {
				msg.ToolImageHandle = *extra.Image
				if err := s.importLegacyToolImages(artifacts, *extra.Image); err != nil {
					return err
				}
			}
			if op.Legacy.Replay != "" {
				if err := s.importLegacyReplay(artifacts, op.Legacy); err != nil {
					return err
				}
			}
			state.Operations = append(state.Operations, op)
			if len(step.Results) == 1 {
				if reply == nil {
					reply = &model.Message{Role: "assistant"}
				}
				for _, c := range step.Calls {
					reply.Calls = append(reply.Calls, model.Call{ID: c.ID, Name: c.Name, Arguments: c.Arguments})
				}
				messages = append(messages, *reply)
				reply = nil
			}
			messages = append(messages, msg)
			if len(step.Calls) == len(step.Results) {
				for _, r := range step.Results {
					messages = appendResultFeedback(messages, r.ID, r.Feedback, r.Created)
				}
				step = InspectStep{}
			}
		case "turn_completed", "interrupted":
			var end struct {
				Files       []FileEvidence
				Partial     *string  `json:"partial_text"`
				Reason      string   `json:"terminal_reason"`
				Completed   []string `json:"completed_tool_names"`
				Replay      *string  `json:"command_replay_ref"`
				Artifact    string   `json:"command_artifact_ref"`
				ReplayBytes *uint64  `json:"command_replay_bytes"`
				Origin      string   `json:"cancellation_origin"`
				Summary     *struct {
					Completed int64 `json:"completed_at_ms"`
					Duration  int64 `json:"turn_duration_ms"`
					Tokens    struct {
						Input  uint64 `json:"input_tokens"`
						Output uint64 `json:"output_tokens"`
					} `json:"token_progress"`
				} `json:"turn_summary"`
			}
			if prompt == nil || json.Unmarshal(data, &end) != nil {
				return ErrInvalidSessionFormat
			}
			var partial string
			if end.Partial != nil {
				partial = *end.Partial
			}
			if kind == "interrupted" && (end.Reason != "" || end.Completed != nil || end.Partial != nil && partial == "") {
				prompt.InterruptionDetails = &model.InterruptionDetails{TerminalReason: end.Reason, CompletedTools: end.Completed, EmptyReply: end.Partial != nil && partial == ""}
			}
			if (end.Replay == nil) != (end.ReplayBytes == nil) || end.Replay != nil && *end.Replay == "" {
				return ErrInvalidSessionFormat
			}
			if len(step.Calls) > 0 {
				if kind != "interrupted" || len(step.Calls) != 1 || len(step.Results) != 0 {
					return ErrInvalidSessionFormat
				}
				c := step.Calls[0]
				call := model.Call{ID: c.ID, Name: c.Name, Arguments: c.Arguments}
				op, result, err := s.importInterruptedTool(artifacts, call, end.Replay)
				if err != nil {
					return err
				}
				if string(c.ProviderResult) != "null" {
					op.Legacy.ProviderResult = c.ProviderResult
				}
				op.Legacy.CancelledCommand = end.Replay != nil || end.Artifact != "" || cancelledCommand == c.ID
				if cancelledWait.CallID == c.ID && call.Name == "subagent" {
					op.Legacy.CancelledWait = true
					op.Legacy.WaitedFor = cancelledWait.Subagents
				}
				state.Operations = append(state.Operations, op)
				messages = append(messages, model.Message{Role: "assistant", Content: partial, Calls: []model.Call{call}, InterruptedTool: true}, result)
				partial = ""
				step = InspectStep{}
			}
			if len(end.Files) > 0 {
				if turnOps == len(state.Operations) {
					return ErrInvalidSessionFormat
				}
				op := turnOps
				for op < len(state.Operations) && state.Operations[op].Legacy == nil {
					op++
				}
				if op == len(state.Operations) {
					return ErrInvalidSessionFormat
				}
				state.Operations[op].Legacy.Files = append(state.Operations[op].Legacy.Files, end.Files...)
			}
			if stopped {
				messages = appendFXRunningMessages(state, messages, running, seenCalls)
			}
			var summary *model.TurnSummary
			if v := end.Summary; v != nil {
				summary = &model.TurnSummary{CompletedMS: v.Completed, DurationMS: v.Duration, Input: v.Tokens.Input, Output: v.Tokens.Output}
			}
			if end.Origin != "" {
				if summary == nil {
					summary = &model.TurnSummary{}
				}
				summary.CancellationOrigin = end.Origin
				summary.FXJournalOrigin = fxPieceEnd
			}
			prompt.ImportedInterruption = kind == "interrupted"
			state.Messages = append(state.Messages, *prompt)
			state.Messages = append(state.Messages, messages...)
			messages = nil
			state.Interrupted = kind == "interrupted"
			if state.Interrupted {
				last := &state.Messages[len(state.Messages)-1]
				last.InterruptedReply = partial
				last.TurnSummary = summary
			} else {
				if reply == nil {
					reply = &model.Message{Role: "assistant"}
				}
				reply.TurnSummary = summary
				state.Messages = append(state.Messages, *reply)
			}
			state.sealFinishedTurns()
			turnOps = len(state.Operations)
			prompt, reply = nil, nil
		default:
			return fmt.Errorf("gx cannot import legacy %s events yet", kind)
		}
		return nil
	})

	if err != nil {
		return err
	}
	if reply != nil || len(step.Calls) > 0 {
		return errors.New("gx cannot import an unfinished legacy turn yet")
	}
	if prompt != nil {
		state.Messages = append(state.Messages, *prompt)
		state.Messages = append(state.Messages, messages...)
		state.Interrupted = true
		state.sealFinishedTurns()
	}
	return nil
}
