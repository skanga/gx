package session

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"gx/internal/filelock"
	"gx/internal/model"
	"gx/internal/profile"
)

// A shared lease pins the source while gx creates its independently writable copy.
func openFXConversation(root, repo, id, dir string, rebind bool) (*Session, error) {
	return openFXFamilyMember(root, repo, id, dir, rebind, nil, nil)
}

// fx takes a read-write handle when resuming. Opening never creates or
// truncates the source. All journal passes use the verified descriptor.
func openFXResumeFile(path string) (*os.File, error) {
	before, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, ErrInvalidSessionFormat
	}
	if err != nil {
		return nil, err
	}
	refused := errors.Join(ErrUnsafeRecoveryPath, os.ErrPermission)
	if !before.Mode().IsRegular() {
		return nil, refused
	}
	f, err := os.OpenFile(path, fxResumeFlags, 0)
	if err != nil {
		return nil, err
	}
	after, err := f.Stat()
	if err != nil || !after.Mode().IsRegular() || !os.SameFile(before, after) {
		f.Close()
		if err != nil {
			return nil, err
		}
		return nil, refused
	}
	return f, nil
}

func openFXFamilyMember(root, repo, id, dir string, rebind bool, parent *Session, child *fxChild) (*Session, error) {
	info, err := os.Lstat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, ErrUnsafeRecoveryPath
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0022 != 0 {
		// A private v2 store prevents other users from reaching its members.
		store, err := os.Lstat(filepath.Dir(dir))
		if err != nil {
			return nil, err
		}
		if !store.IsDir() || store.Mode().Perm()&0077 != 0 {
			return nil, ErrUnsafeRecoveryPath
		}
	}
	lock, err := openFXResumeFile(filepath.Join(dir, "lock"))
	if err != nil {
		return nil, err
	}
	defer lock.Close()
	if err = filelock.TryShared(lock); err != nil {
		return nil, err
	}
	log, err := openFXResumeFile(filepath.Join(dir, "log.jsonl"))
	if err != nil {
		return nil, err
	}
	defer log.Close()
	stat, err := log.Stat()
	if err != nil {
		return nil, err
	}
	view := fxJournalView{dir: dir, file: log, length: stat.Size()}
	var movedRef json.RawMessage
	var family fxFamily
	summary, isRoot, err := scanFXJournal(io.NewSectionReader(log, 0, view.length), view.length, id, nil, func(r fxRecord) error {
		if r.Kind == "set" && r.Key == "moved_files" {
			movedRef = r.Value
		}
		return family.observeForImport(dir, r)
	})
	if err != nil {
		return nil, err
	}
	if parent == nil && !isRoot {
		return nil, ErrChildSession
	}
	if parent != nil && (isRoot || family.parent != parent.id) || !rebind && !sameWorkspace(summary.Workspace, repo) {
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
	if parent != nil {
		s.childDepth = parent.childDepth + 1
		// This parent's snapshot has not been published. A previous failed
		// import may have left a private child copy from an older source turn.
		err = s.importFXJournal(repo, view, summary, family, child, movedRef)
	} else if err = s.load(repo, rebind); errors.Is(err, os.ErrNotExist) {
		if _, e := os.Lstat(s.path); errors.Is(e, os.ErrNotExist) {
			err = s.importFXJournal(repo, view, summary, family, nil, movedRef)
		}
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (s *Session) importFXJournal(repo string, view fxJournalView, summary Summary, family fxFamily, child *fxChild, movedRef json.RawMessage) error {
	dir := view.dir
	artifacts := fxArtifacts{dir: dir}
	if err := artifacts.loadMoved(movedRef); err != nil {
		return err
	}
	state := snapshot{Version: 1, Repository: summary.Workspace, Workspace: repo, Title: summary.Title, Language: "und"}
	roster := fxFamily{forkSeq: family.forkSeq}
	var instructions string
	var prefsValue, permissions, clientPrompt, usageValue json.RawMessage
	var recordMap string
	var cuts []fxCut
	var betweenTurns bool
	var starts []fxTurnStart
	var accepted []fxRecord
	settled := make(map[uint64]bool)
	// scanFXJournal validates the final value. Earlier malformed settings
	// can be corrected later, so only valid updates affect turn seals.
	observeLanguage := func(raw json.RawMessage) {
		if language, err := fxLanguage(raw); err == nil {
			state.Language = language
		}
	}
	observe := func(r fxRecord) error {
		switch r.Kind {
		case "turn_started":
			betweenTurns = false
		case "turn_committed", "turn_interrupted":
			betweenTurns = true
		case "child_spawned", "child_finished":
			if err := roster.observe(r); err != nil {
				return err
			}
			roster.addressed().setRoster(&state)
			return nil
		case "compacted":
			return nil
		case "snapshot":
			var saved struct{ Language json.RawMessage }
			if json.Unmarshal(r.State, &saved) != nil {
				return ErrInvalidSessionFormat
			}
			observeLanguage(saved.Language)
		case "set":
			switch r.Key {
			case "compaction_records":
				var ref struct{ Map string }
				if json.Unmarshal(r.Value, &ref) != nil || ref.Map == "" {
					return ErrInvalidSessionFormat
				}
				recordMap = ref.Map
			case "prefs":
				prefsValue = r.Value
			case "permissions":
				permissions = r.Value
			case "tool_identities":
				state.ToolIdentities = restoreToolIdentities(r.Value)
			case "client_prompt":
				clientPrompt = r.Value
			case "usage":
				usageValue = r.Value
			case "language":
				// Each turn seal captures the language available to a fork at that turn.
				observeLanguage(r.Value)
			case "v1_source":
				if n := len(state.TurnSeals); n > 0 && betweenTurns && isConversionMarker(r.Value) {
					state.TurnSeals[n-1].ForkLanguage = state.Language
				}
			case "workspace", "title", "moved_files":
			default:
				return fmt.Errorf("gx cannot import fx setting %s yet", r.Key)
			}
		case "input_accepted", "input_delivered", "input_withdrawn":
			var id uint64
			if json.Unmarshal(r.ID, &id) != nil || id == 0 {
				return ErrInvalidSessionFormat
			}
			if r.Kind == "input_accepted" {
				accepted = append(accepted, r)
			} else {
				settled[id] = true
			}

		}
		return nil
	}
	err := s.replayLegacyTurns(&state, artifacts, restoreFXImages, func(emit legacyEventSink) error {
		visit := func(r fxRecord) error {
			if err := observe(r); err != nil {
				return err
			}
			if r.Kind == "item" && (r.Type == "cancelled_command" || r.Type == "cancelled_wait" || r.Type == "subagent_started" || r.Type == "opened_record" || r.Type == "tool_display_output") {
				data, err := fxPiece(dir, r.Data)
				if err != nil {
					return nil
				} // Optional transcript notes can be lost independently of the turn.
				return emit(*r.TS, r.Type, data)
			}
			if r.Kind == "item" && (r.Type == "author" || r.Type == "child_report" || r.Type == "context_note" || r.Type == "runtime_context" || r.Type == "turn_effort" || r.Type == "toolbox_menu" || r.Type == "toolbox_noted" || r.Type == "model_call") {
				data, err := fxPiece(dir, r.Data)
				if err != nil {
					return err
				}
				return emit(*r.TS, r.Type, data)
			}
			return nil
		}
		projected, _, err := view.projectTurns(summary.ID, visit, func(r fxRecord, kind string, data json.RawMessage) error {
			switch kind {
			case "user", "fx_extend_user":
				index := len(state.Messages)
				if kind == "fx_extend_user" {
					index = 0
					if n := len(state.TurnSeals); n > 0 {
						index = state.TurnSeals[n-1].End
					}
				}
				starts = append(starts, fxTurnStart{r.Turn, r.Seq, index})
			case "fx_compacted":
				var cut fxCut
				if json.Unmarshal(data, &cut) != nil {
					return ErrInvalidSessionFormat
				}
				if n := len(state.TurnSeals); betweenTurns && n > 0 {
					cut.afterFinishedMessages = state.TurnSeals[n-1].End
				}
				cut.seq = r.Seq
				cut.recordMap = recordMap
				cuts = append(cuts, cut)
				if !betweenTurns && len(starts) > 0 && cut.From != nil {
					open := starts[len(starts)-1].number
					var covered uint64
					if open == *cut.From {
						covered = cut.Steps
					}
					steps, _ := json.Marshal(covered)
					return emit(*r.TS, "fx_compacted_open", steps)
				}
			}
			return emit(*r.TS, kind, data)
		})
		summary.Turns = projected.Turns
		return err
	})
	if err != nil {
		return err
	}
	if language := view.conversion.confirmed; language != "" && len(state.TurnSeals) > 0 {
		state.Language = language
		state.TurnSeals[len(state.TurnSeals)-1].ForkLanguage = language
	}
	if prefsValue != nil {
		if instructions, err = restoreFXPreferences(&state, prefsValue, child != nil); err != nil {
			return err
		}
	}
	if permissions != nil {
		state.SavedPermissions, err = decodeSavedPermissions(permissions)
		if err != nil {
			return errors.Join(ErrInvalidFXSetting, err)
		}
	}
	state.ClientPrompt = clientPrompt
	if usageValue != nil {
		var usage model.Usage
		if json.Unmarshal(usageValue, &usage) != nil {
			usage = model.Usage{}
		}
		state.ImportedUsage = &usage
	}
	if err := view.restoreCheckpoints(&state, summary.ID, child == nil, cuts, starts); err != nil {
		return err
	}
	if artifacts.moved != nil {
		if err := artifacts.restoreMovedRecords(&state); err != nil {
			return err
		}
	}
	turns := len(state.TurnSeals)
	if state.SuspendedSystem != nil {
		turns++
	}
	if turns != summary.Turns {
		return ErrInvalidSessionFormat
	}
	state.RestoredDraft, err = restoreFXInputs(dir, accepted, settled)
	if err != nil {
		return err
	}
	if state.SavedPermissions != nil {
		state.SavedPermissions.AfterMessages = len(state.Messages)
	}
	if child != nil {
		if state.Model == nil {
			return ErrInvalidSessionFormat
		}
		work, err := child.savedWork(instructions)
		if err != nil {
			return err
		}
		if work.Purpose == "" {
			work.Purpose = state.childWork().Purpose
		}
		if work.Outcome == "interrupted" && state.SuspendedSystem != nil {
			start := 0
			if n := len(state.TurnSeals); n > 0 {
				start = state.TurnSeals[n-1].End
			}
			if start < len(state.Messages) {
				prompt := state.Messages[start]
				if prompt.Role == "user" && (prompt.ChildWorkID == child.work || prompt.ChildWorkID == "") {
					state.SuspendedSystem, state.TurnRunning, state.TurnCrashes = nil, false, 0
					state.Interrupted = true
				}
			}
		}
		state.ChildWork = &work
		state.AgentProfile, err = profile.ImportFXAgent(child.spawn)
		if err != nil {
			return err
		}
		state.AgentProfile.Provider, state.AgentProfile.Model, state.AgentProfile.Effort = state.Model.Connection, state.Model.ID, state.Effort
	}
	if err := artifacts.restoreMovedOutputs(s, &state); err != nil {
		return err
	}
	if err := artifacts.copyWebArtifacts(s, &state); err != nil {
		return err
	}
	if view.fork {
		if err := view.finishFork(s, &state, family, summary.ID, child == nil); err != nil {
			return err
		}
		// The copied turns keep their original times. The fork itself first
		// appears in the catalog when its new snapshot is saved.
		state.ActiveAt = 0
		state.Summary = nil
		return s.saveFork(state, state.Title == "")
	} else if err := family.restoreChildren(s, &state, filepath.Dir(dir)); err != nil {
		return err
	}
	title := summary.Title
	if title == "" {
		title = "Untitled session"
	}
	return s.saveWithSummary(state, time.UnixMilli(summary.Updated).UnixNano(), &displaySummary{Created: summary.Created, Title: title, Turns: turns})
}

// resumeFXTurn restores a crashed request as one open native turn. A tool may
// have made changes before its result reached disk, so supply its outcome to
// the provider and leave the decision to run it again to the resumed request.
func resumeFXTurn(state *snapshot, prompt, reply *model.Message, messages []model.Message, step, running InspectStep, crashed bool) {
	if len(step.Results) == 0 && len(step.Calls) > 0 {
		if reply == nil {
			reply = &model.Message{Role: "assistant"}
		}
		for _, c := range step.Calls {
			reply.Calls = append(reply.Calls, c.modelCall())
		}
		messages = append(messages, *reply)
		reply = nil
	}
	if reply != nil {
		last := prompt
		if len(messages) > 0 {
			last = &messages[len(messages)-1]
		}
		last.InterruptedReply = reply.Content
	}
	// Running markers precede execution and may also precede the durable
	// call/result pair. Preserve completed results and answer each gap once.
	answered := make(map[string]bool)
	for _, r := range step.Results {
		answered[r.ID] = true
	}
	for _, c := range step.Calls {
		if !answered[c.ID] {
			messages = appendFXUncertainResult(state, messages, c, false)
		}
	}
	for _, r := range step.Results {
		if r.ResultMetadata != nil {
			messages = appendResultFeedback(messages, r.ID, r.Feedback, r.Created)
		}
	}
	for _, c := range step.Calls {
		running.Calls = slices.DeleteFunc(running.Calls, func(marker InspectCall) bool { return marker.ID == c.ID })
	}
	messages = appendFXRunningMessages(state, messages, running)
	state.Messages = append(state.Messages, *prompt)
	state.Messages = append(state.Messages, messages...)
	state.Interrupted = false
	state.SuspendedSystem = new(string)
	state.TurnRunning = crashed
}

func appendFXRunningMessages(state *snapshot, messages []model.Message, running InspectStep) []model.Message {
	batch := model.Message{Role: "assistant"}
	if running.Assistant != nil {
		batch.Content = *running.Assistant
	}
	for _, c := range running.Calls {
		batch.Calls = append(batch.Calls, c.modelCall())
	}
	if len(batch.Calls) > 0 {
		messages = append(messages, batch)
		for _, c := range running.Calls {
			messages = appendFXUncertainResult(state, messages, c, true)
		}
	}
	return messages
}

func appendFXUncertainResult(state *snapshot, messages []model.Message, c InspectCall, wasRunning bool) []model.Message {
	result := fxUnfinishedResult(c)
	call := c.modelCall()
	state.Operations = append(state.Operations, Operation{Call: call, Status: "uncertain", Result: result.Output, Legacy: &legacyToolResult{RunningAtInterruption: wasRunning, InspectResult: result, ProviderResult: c.ProviderResult}})
	return append(messages, model.Message{Role: "tool", ToolCallID: c.ID, Content: result.Output, ToolFailed: true})
}

// fx recovery v1 records encode the clean-exit flag in bit zero. Only trust
// the flag when the version, enums, reserved bytes and trailing CRC all match.
func fxClosedCleanly(data []byte) bool {
	const prefix = `{"record":"`
	if len(data) != len(prefix)+64+2 || !bytes.HasPrefix(data, []byte(prefix)) || !bytes.HasSuffix(data, []byte(`"}`)) {
		return false
	}
	var record [32]byte
	if _, err := hex.Decode(record[:], data[len(prefix):len(data)-2]); err != nil {
		return false
	}
	phase, flags, need := record[1], record[2], record[3]
	return record[0] == 1 && phase >= 1 && phase <= 3 && flags&1 != 0 && flags&^byte(7) == 0 &&
		need <= 8 && ((phase == 3) == (need != 0)) && record[9] <= 12 && record[10] <= 12 &&
		binary.LittleEndian.Uint32(record[16:20]) == 0 && binary.LittleEndian.Uint32(record[24:28]) == 0 &&
		binary.LittleEndian.Uint32(record[28:]) == crc32.ChecksumIEEE(record[:28])
}

const fxUnfinishedToolResult = "fx stopped while this tool was running, so it may have partly run. Check its effects before running it again."

func fxUnfinishedResult(call InspectCall) InspectResult {
	return InspectResult{ResultMetadata: &ResultMetadata{Feedback: []string{}}, ID: call.ID, Name: call.Name, Status: "failure", Output: fxUnfinishedToolResult, OutputBytes: len(fxUnfinishedToolResult), StoredBytes: len(fxUnfinishedToolResult)}
}

// ErrInvalidFXSetting identifies an invalid saved value in a recognized setting.
var ErrInvalidFXSetting = errors.New("invalid fx session setting value")

func restoreFXPreferences(state *snapshot, raw json.RawMessage, child bool) (string, error) {
	var fields fxBodyFields
	if json.Unmarshal(raw, &fields) != nil {
		return "", ErrInvalidSessionFormat
	}
	var instructions string
	if child && fields["instructions"] != nil && !fields.required("instructions", &instructions) {
		return "", ErrInvalidSessionFormat
	}
	delete(fields, "instructions")
	if !validSavedPreferenceFields(fields) {
		return "", ErrInvalidSessionFormat
	}
	provider := legacyProvider("gateway")
	modelKey := "model"
	if fields["connection_id"] != nil {
		var connection string
		if !fields.required("connection_id", &connection) {
			return "", ErrInvalidSessionFormat
		}
		if connection != "vercel" {
			return "", ErrInvalidFXSetting
		}
		modelKey = "model_id"
	} else if fields["provider"] != nil && !fields.required("provider", &provider) {
		return "", ErrInvalidFXSetting
	}
	var id, effort string
	if !fields.required(modelKey, &id) || !fields.required("effort", &effort) {
		return "", ErrInvalidSessionFormat
	}
	effort, err := model.ParseEffort(effort)
	if !model.ValidModelID(id) || err != nil {
		return "", ErrInvalidFXSetting
	}
	var fast, ultra bool
	if !fields.required("fast_mode", &fast) || fields["ultrafast_mode"] != nil && !fields.required("ultrafast_mode", &ultra) {
		return "", ErrInvalidSessionFormat
	}
	state.Model = &modelPreference{Connection: string(provider), ID: id}
	state.Effort, state.Fast, state.Ultrafast = effort, &fast, &ultra
	return instructions, nil
}
