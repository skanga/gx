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
	"slices"
	"strings"
	"time"
	"unicode/utf8"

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
	meta, err := legacyDiscoveryHeader(source, id)
	if meta.Version == 3 && meta.generation != "" && errors.Is(err, os.ErrNotExist) {
		return nil, false, ErrSessionUpdating
	}
	if err != nil {
		return nil, false, err
	}
	if meta.Child || (!rebind && !sameWorkspace(repo, meta.Workspace)) {
		return nil, false, os.ErrNotExist
	}
	if !filepath.IsAbs(meta.Origin) || !filepath.IsAbs(meta.Workspace) {
		return nil, false, ErrInvalidSessionFormat
	}
	dir, err := sessionDir(root, meta.Workspace)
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
			} else if fresh {
				for _, file := range family.leftOut {
					s.conversionNotices = append(s.conversionNotices, file.notice(filepath.Dir(source)))
				}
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
	// Converted journals start in the saved workspace. A subsequent rebind
	// changes the active workspace without moving the session storage.
	state := snapshot{Version: 1, Repository: m.Workspace, Workspace: repo, Title: m.Title, Language: m.Language, Effort: m.Effort, Fast: m.Fast, Ultrafast: m.Ultrafast}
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
	if filepath.Base(filepath.Dir(s.path)) != repositoryKey(m.Workspace) {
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
			if m.Version == 4 && e.Name() == "recovery.json" {
				return legacyCheckpointReadError{"SessionPathUnsafe", ErrUnsafeRecoveryPath}
			}
			return ErrUnsafeRecoveryPath
		}
		// Only named session files participate in import. The cleanup
		// fingerprint keeps the source directory when it has unrelated files.
		switch e.Name() {
		case "terminal":
			hasTerminal = info.IsDir()
		case "events.jsonl":
			if m.Version < 3 {
				return ErrUnsupportedVersion
			}
		case "recovery.json":
			if m.Version != 4 {
				return ErrUnsupportedVersion
			}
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
		}
	}
	var journal io.Reader
	if m.Version < 4 {
		// Inline turns have only the creation timestamp.
		m.Created = max(m.Created, 0)
		m.Updated = m.Created
	} else {
		f, err := openSnapshotFile(filepath.Join(dir, "events.jsonl"))
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if f != nil {
			defer f.Close()
			journal = f
		}
	}
	if err := s.replayLegacySource(&state, m, dir, journal, nil, false); err != nil {
		return err
	}
	if err := (fxArtifacts{dir: dir}).restoreMovedRecords(&state); err != nil {
		return err
	}
	if family.bulk {
		if err := family.checkResultFiles(dir, id, state.Operations); err != nil {
			return err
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
	if m.Version < 4 {
		title = summarize(state, m.Created).Title
	}
	if title == "" {
		title = "Untitled session"
	}
	// The fx v2 catalog counts even an empty converted session once.
	// Inspection still reads the actual turns from the transcript.
	turns := max(1, len(state.TurnSeals))
	return s.saveWithSummary(state, activity, &displaySummary{Created: m.Created, Title: title, Turns: turns})
}

func (s *Session) replayLegacySource(state *snapshot, meta legacyHeader, dir string, journal io.Reader, boundary *int64, cut bool) error {
	// fx writes the language preference after the imported turns. A fork
	// at a committed turn only sees preferences already present at that point.
	state.Language = "und"
	defer func() { state.Language = meta.Language }()
	if cut {
		state.ActiveAt = max(1, time.UnixMilli(meta.Created).UnixNano())
	}
	if meta.Version < 4 {
		return s.replayLegacyTurns(state, fxArtifacts{dir: dir}, restoreLegacyImages, func(emit legacyEventSink) error {
			return meta.readInlineTurns(true, legacyWholeTurns(meta.Created, emit))
		})
	}
	if journal == nil {
		journal = strings.NewReader("")
	}
	return s.replayLegacyJournal(state, dir, journal, boundary, cut)
}

// Inline history and a salvaged journal are imported as whole turns.
// The clock only advances when a retained turn has a completion time.
func legacyWholeTurns(created int64, emit legacyEventSink) legacyEventSink {
	stamp := max(created, 0)
	return func(_ int64, kind string, data json.RawMessage) error {
		if kind == "turn_completed" || kind == "interrupted" {
			var end struct {
				Summary struct {
					Completed int64 `json:"completed_at_ms"`
				} `json:"turn_summary"`
			}
			if json.Unmarshal(data, &end) == nil {
				stamp = max(stamp, end.Summary.Completed)
			}
		}
		return emit(stamp, kind, data)
	}
}

// A salvage scan records a boundary only after the frame and its effects have
// been validated. Replaying a cut must ignore checkpoints from the damaged suffix.
func (s *Session) replayLegacyJournal(state *snapshot, dir string, f io.Reader, boundary *int64, cut bool) error {
	return s.replayLegacyTurns(state, fxArtifacts{dir: dir}, restoreLegacyImages, func(emit legacyEventSink) error {
		if cut {
			emit = legacyWholeTurns(0, emit)
		}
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
					return recovery.replay(lastStamp, "", nil)
				}
				if recovery != nil {
					// A validated base64 user text contains non-UTF-8 bytes.
					// The conversation event requires UTF-8 in both text fields.
					if recovery.user["text"][0] != '"' || !utf8.ValidString(recovery.partial) {
						return errInvalidConvertedEvent
					}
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
					return emit(lastStamp, "legacy_end_of_log", json.RawMessage(`{"reason":"failed"}`))
				}
				return nil
			}
			if err != nil {
				return err
			}
			frame, err := decodeLegacyFrame(line, seq, true)
			if err != nil {
				return err
			}
			kind, data := frame.kind, frame.data
			lastStamp = frame.stamp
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
			}
			emitKind := kind
			if kind == "tool_result" {
				emitKind = "legacy_journal_result"
			}
			if err := emit(frame.stamp, emitKind, data); err != nil {
				return err
			}
			coverage.observe(kind, data)
			offset += int64(len(line))
			if boundary != nil && (!open || kind == "context_checkpoint") {
				*boundary = offset
			}
		}
	})
}

type legacyEventSink func(int64, string, json.RawMessage) error

const errInvalidConvertedEvent = legacyFormatError("the conversion failed (InvalidConversationEvent)")

func (s *Session) replayLegacyTurns(state *snapshot, artifacts fxArtifacts, restoreImages func(string, []legacyPromptImage) ([]model.Image, error), read func(legacyEventSink) error) error {
	var prompt, reply *model.Message
	var pendingReplay *fxReplay
	var checkpoints, replyRevision int
	var retainedAcrossCut, legacyCutInTurn bool
	var step, running InspectStep
	var messages []model.Message
	var runtimeText string
	var cancelledCommand string
	var cancelledWait fxCallNote
	turnOps := len(state.Operations)
	finishStandalone := func() {
		reply.StandaloneResponse = true
		messages = append(messages, *reply)
		reply = nil
	}
	appendBatchCalls := func() {
		if reply == nil {
			reply = &model.Message{Role: "assistant"}
		}
		for _, c := range step.Calls {
			reply.Calls = append(reply.Calls, c.modelCall())
		}
		messages = append(messages, *reply)
		reply = nil
	}
	err := read(func(stamp int64, kind string, data json.RawMessage) error {
		journalResult := kind == "legacy_journal_result"
		if journalResult {
			kind = "tool_result"
		}
		stopped := kind == "fx_interrupted"
		fxPieceEnd := kind == "fx_interruption_piece"
		openBatch := kind == "legacy_end_of_log" && len(step.Calls) > 1
		if stopped || fxPieceEnd || kind == "legacy_end_of_log" {
			kind = "interrupted"
		}
		state.ActiveAt = max(state.ActiveAt, time.UnixMilli(stamp).UnixNano())
		// Tool-call IDs in the replay refer to the batch following the assistant item.
		hadReplay := pendingReplay != nil
		switch kind {
		case "assistant", "tool_result", "legacy_recovery_result", "legacy_archived_result", "turn_completed", "fx_resume_turn", "fx_resume_closed", "fx_resume_yielded", "steering", "interrupted":
			if pendingReplay != nil {
				if kind != "interrupted" || len(step.Calls) == 0 || openBatch {
					if err := pendingReplay.restore(reply, step.Calls, replyRevision); err != nil {
						return err
					}
				}
				pendingReplay = nil
			}
		}
		// fx closes an unmarked assistant step when the next assistant arrives
		// or the turn is interrupted. A signed reply also closes before steering.
		if reply != nil && len(step.Calls) == 0 && (kind == "assistant" || kind == "interrupted" || kind == "steering" && hadReplay) {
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
			running = InspectStep{}
			state.Operations = state.Operations[:turnOps]
			prompt, reply, messages, pendingReplay = nil, nil, nil, nil
			step = InspectStep{}
		case "author":
			if prompt == nil {
				return ErrInvalidSessionFormat
			}
			var by string
			known := jsonwire.Valid(data) && decodeFXFields(data, map[string]any{"by": &by})
			prompt.ParentAuthored = known && by == "parent"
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
			legacyCutInTurn = prompt != nil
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
		case "fx_compacted", "fx_compacted_open":
			checkpoints++
			retainedAcrossCut = false
			if kind == "fx_compacted_open" && prompt != nil {
				var covered uint64
				if err := json.Unmarshal(data, &covered); err != nil {
					return err
				}
				var steps uint64
				for _, m := range messages {
					if m.StandaloneResponse || len(m.Calls) != 0 {
						steps++
					}
				}
				openStep := pendingReplay != nil || len(step.Calls) > 0 || running.Assistant != nil || len(running.Calls) > 0
				if openStep && len(step.Results) == 0 {
					steps++
				}
				retainedAcrossCut = steps > covered
			}
		case "fx_resume_turn", "fx_resume_closed", "fx_resume_yielded":
			if prompt == nil {
				return ErrInvalidSessionFormat
			}
			if err := json.Unmarshal(data, &state.TurnCrashes); err != nil {
				return err
			}
			resumeFXTurn(state, prompt, reply, messages, step, running, kind == "fx_resume_turn")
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
			retainedAcrossCut, legacyCutInTurn = false, false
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
				if !validConversationIdentity(work) {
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
			// fx counts the whole open turn as retained when the cut left
			// a step in it, including a signed reply written after the cut.
			if retainedAcrossCut {
				replyRevision--
			}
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
			running.Calls = slices.DeleteFunc(running.Calls, func(c InspectCall) bool { return c.ID == id })
		case "tool_result", "legacy_recovery_result", "legacy_archived_result":
			if !step.addLegacyResult(data) {
				if kind == "legacy_recovery_result" {
					return errInvalidConvertedEvent
				}
				return ErrInvalidSessionFormat
			}
			result := step.Results[len(step.Results)-1]
			var extra struct {
				Review bool    `json:"review_feedback"`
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
					if kind == "legacy_recovery_result" {
						return errInvalidConvertedEvent
					}
					return err
				}
				body, images = saved.Body, saved.Images
			}
			op, msg, err := importLegacyResult(artifacts, call, result, len(step.Results)-1, extra.Replay, body)
			if err != nil {
				return err
			}
			op.Legacy.ShowPreviewHandle = journalResult && result.Truncated
			msg.ReviewFeedback = extra.Review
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
				appendBatchCalls()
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
				FXReason    string   `json:"reason"`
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
			if end.Reason == "" {
				end.Reason = end.FXReason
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
			if openBatch {
				if len(step.Results) == 0 {
					appendBatchCalls()
				}
				completed := make(map[string]bool, len(step.Results))
				for _, r := range step.Results {
					completed[r.ID] = true
				}
				order := len(step.Results)
				for _, c := range step.Calls {
					if !completed[c.ID] {
						messages = appendFXUncertainResult(state, messages, c, true)
						state.Operations[len(state.Operations)-1].Legacy.Order = order
						order++
					}
				}
				for _, r := range step.Results {
					messages = appendResultFeedback(messages, r.ID, r.Feedback, r.Created)
				}
				step = InspectStep{}
			} else if len(step.Calls) > 0 {
				if kind != "interrupted" || len(step.Calls) != 1 || len(step.Results) != 0 {
					return ErrInvalidSessionFormat
				}
				c := step.Calls[0]
				call := c.modelCall()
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
			if end.Files != nil {
				prompt.FileEvidence = &end.Files
			}
			if stopped {
				messages = appendFXRunningMessages(state, messages, running)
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
			// The fx v1 converter emits in-turn checkpoints before the whole
			// open turn. Its earlier steps therefore share the final reply's prefix.
			if legacyCutInTurn {
				for i := range messages {
					setMessageCheckpoint(&messages[i], checkpoints)
				}
				if reply != nil {
					setMessageCheckpoint(reply, checkpoints)
				}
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
	indexImportedCalls(state)

	return nil
}

// Keep notices on the converted session until a host accepts the open.
// A discarded picker result must never print into the previous conversation.
func (s *Session) TakeConversionNotices() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	notices := s.conversionNotices
	s.conversionNotices = nil
	return notices
}

func (f ConversionFile) notice(base string) string {
	name := f.File
	if f.Member != f.ID {
		name += " of its subagent " + f.Member
	}
	return fmt.Sprintf("This session was converted without %s because %s. Its earlier folder %s keeps it.", name, f.Reason, filepath.Join(base, f.Member))
}
