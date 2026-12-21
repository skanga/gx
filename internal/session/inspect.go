package session

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"gx/internal/jsonwire"
	"gx/internal/model"
)

var ErrUnsupportedVersion = errors.New("record uses an unsupported session version")

var ErrNoSavedSessions = errors.New("no saved sessions for this workspace")

var ErrNoReadableSessions = errors.New("saved sessions are unreadable; run `gx doctor` for recovery guidance")

type TurnImage struct {
	Path      string `json:"path"`
	MediaType string `json:"media_type"`
}
type TurnUser struct {
	workID string
	Text   string      `json:"text"`
	Images []TurnImage `json:"images"`
}

// fx includes the work ID in its journal but omits it from session detail JSON.
func (u *TurnUser) UnmarshalJSON(raw []byte) error {
	type plain TurnUser
	var saved struct {
		plain
		Text jsonwire.DurableText `json:"text"`
		Work *string              `json:"work_id"`
	}
	saved.plain.Images = []TurnImage{}
	if err := json.Unmarshal(raw, &saved); err != nil {
		return err
	}
	*u = TurnUser(saved.plain)
	u.Text = string(saved.Text)
	if saved.Work != nil {
		if !validConversationIdentity(*saved.Work) {
			return ErrInvalidSessionFormat
		}
		u.workID = *saved.Work
	}
	return nil
}

type InspectCall struct {
	providerExecuted bool
	ID               string          `json:"id"`
	Name             string          `json:"name"`
	Arguments        string          `json:"arguments_json"`
	ProviderResult   json.RawMessage `json:"provider_result,omitempty"`
}
type ResultMetadata struct {
	Handle         string          `json:"output_handle,omitempty"`
	Preview        *string         `json:"preview,omitempty"`
	Truncated      bool            `json:"truncated"`
	ProviderNative bool            `json:"provider_native"`
	Created        int64           `json:"created_at_ms"`
	Feedback       []string        `json:"permission_feedback"`
	Presentation   json.RawMessage `json:"committed_file_presentation,omitempty"`
}

type InspectResult struct {
	*ResultMetadata
	ID          string `json:"tool_call_id"`
	Name        string `json:"tool_name"`
	Status      string `json:"status"`
	Output      string `json:"output"`
	OutputBytes int    `json:"output_bytes"`
	StoredBytes int    `json:"stored_output_bytes"`
}
type InspectStep struct {
	Assistant *string         `json:"assistant"`
	Calls     []InspectCall   `json:"tool_calls"`
	Results   []InspectResult `json:"tool_results"`
}
type FileEvidence = model.FileEvidence

type InspectSteering struct {
	Text   string  `json:"text"`
	Prefix *string `json:"assistant_prefix"`
	After  int     `json:"after_tool_step_count"`
}
type TurnExecution struct {
	hasContextNotes   bool
	WorkspaceCaptures []json.RawMessage  `json:"workspace_captures,omitempty"`
	SchemaVersion     int                `json:"schema_version"`
	ModelCalls        []model.CallRecord `json:"-"`
	Steering          []InspectSteering  `json:"steering"`
	Files             []FileEvidence     `json:"files"`
	Steps             []InspectStep      `json:"tool_steps"`
}

// IsEmpty reports whether there is execution evidence for session inspection.
// fx keeps model calls in the journal and full transcript only. Context
// notes count as execution evidence even though their text stays private.
func (e *TurnExecution) IsEmpty() bool {
	return !e.hasContextNotes && len(e.Steps) == 0 && len(e.Steering) == 0 && len(e.WorkspaceCaptures) == 0 && len(e.Files) == 0
}

type InterruptedTools struct {
	Call      *InspectCall `json:"tool_call"`
	Completed []string     `json:"completed_tool_names"`
}
type CompactedSummary struct {
	Summary     string `json:"summary"`
	Removed     int    `json:"removed_turn_count"`
	Compactions int    `json:"compaction_count"`
}

type InspectTurn struct {
	*CompactedSummary
	*InterruptedTools
	TerminalReason     string         `json:"-"`
	CancellationOrigin string         `json:"-"`
	Kind               string         `json:"kind"`
	User               TurnUser       `json:"user"`
	Assistant          *string        `json:"assistant"`
	Execution          *TurnExecution `json:"execution,omitempty"`
}

func (t InspectTurn) MarshalJSON() ([]byte, error) {
	if t.CompactedSummary != nil {
		return json.Marshal(struct {
			Kind string `json:"kind"`
			*CompactedSummary
		}{t.Kind, t.CompactedSummary})
	}
	if t.InterruptedTools != nil && t.Call != nil && len(t.Call.ProviderResult) != 0 {
		// The public transcript shows the pending call's inputs. Resume
		// retains the provider's receipt on the original call.
		tools := *t.InterruptedTools
		call := *tools.Call
		call.ProviderResult = nil
		tools.Call = &call
		t.InterruptedTools = &tools
	}
	if t.Kind == "interrupted" && t.Execution != nil && t.Execution.IsEmpty() {
		t.Execution = nil
	}
	type plain InspectTurn
	return json.Marshal(plain(t))
}

type Detail struct {
	Address  string        `json:"address,omitempty"`
	Kind     string        `json:"kind"`
	ID       string        `json:"id"`
	Created  int64         `json:"created_at_ms"`
	Updated  int64         `json:"updated_at_ms"`
	Total    int           `json:"history_len"`
	First    int           `json:"first_turn,omitempty"`
	Language string        `json:"conversation_language"`
	History  []InspectTurn `json:"history"`
}

// Derive the file list from the recorded operation, including a tool run
// through toolbox. Reading the current checkout would change historical facts.
func (e *TurnExecution) recordFile(op Operation) {
	switch op.Status {
	case "started", "cancelled", "uncertain":
		return
	}
	var action string
	switch op.Call.Name {
	case "read_file":
		action = "read"
	case "write_file":
		action = "write"
	case "edit_file":
		action = "edit"
	case "list_files", "glob_files", "search", "grep_files":
		action = "search"
	default:
		return
	}
	var args struct{ Path, Directory, Query string }
	if err := json.Unmarshal([]byte(op.Call.Arguments), &args); err != nil {
		return
	}
	path := args.Path
	if path == "" && action == "search" {
		path = args.Directory
		if path == "" {
			path = args.Query
		}
		if path == "" {
			path = "."
		}
	}
	if path == "" {
		return
	}
	status := "failure"
	if op.Status == "completed" || op.Status == "success" {
		status = "success"
	}
	if status == "success" && (action == "write" || action == "edit") {
		for i, prior := range e.Files {
			if prior.Path == path && prior.Action == "read" {
				e.Files[i].Stale = true
			}
		}
	}
	e.Files = append(e.Files, FileEvidence{Path: path, CallID: op.Call.ID, Tool: op.Call.Name, Action: action, Status: status, FullFileView: status == "success" && action == "read" && op.FullFileView})
}

func (t *InspectTurn) interrupt(operations map[string]Operation) {
	t.Kind = "interrupted"
	explicit := t.InterruptedTools != nil
	if !explicit {
		t.InterruptedTools = &InterruptedTools{Completed: []string{}}
	}
	if t.Execution.IsEmpty() && len(t.Execution.ModelCalls) == 0 {
		t.Execution = nil
		return
	}
	if explicit {
		return
	}
	for i, step := range t.Execution.Steps {
		for _, call := range step.Calls {
			if len(call.ProviderResult) > 0 && string(call.ProviderResult) != "null" {
				t.Completed = append(t.Completed, call.Name)
				continue
			}
			switch operations[call.ID].Status {
			case "completed", "success", "error":
				t.Completed = append(t.Completed, call.Name)
			case "", "started", "uncertain", "cancelled":
				if i == len(t.Execution.Steps)-1 && t.Call == nil {
					t.Call = &call
				}
			}
		}
	}
}

func LatestSummary(root, repo string) (Summary, error) {
	page, err := SavedPage(root, repo, false, 1, "")
	if err != nil {
		return Summary{}, err
	}
	if page.Count == 0 {
		if page.Skipped > 0 {
			return Summary{}, ErrNoReadableSessions
		}
		return Summary{}, ErrNoSavedSessions
	}
	return page.Sessions[0], nil
}

func openSnapshotFile(path string) (*os.File, error) {
	entry, err := os.Lstat(path)
	if err != nil {
		return nil, err
	}
	if !entry.Mode().IsRegular() {
		return nil, ErrUnsafeRecoveryPath
	}
	return openForListing(path)
}

// Explicit session IDs belong to the profile. Try this workspace first so
// normal inspections and forks do not scan the whole profile.
func openSnapshot(root, repo, id string) (*os.File, error) {
	if !validID(id) {
		return nil, os.ErrNotExist
	}
	dir, _, err := location(root, repo)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(dir, id+".json")
	f, err := openSnapshotFile(path)
	if errors.Is(err, os.ErrNotExist) {
		dirs, e := catalogDirs(dir)
		if e != nil {
			return nil, e
		}
		for _, other := range dirs {
			if other == dir {
				continue
			}
			path = filepath.Join(other, id+".json")
			f, err = openSnapshotFile(path)
			if !errors.Is(err, os.ErrNotExist) {
				break
			}
		}
	}
	if err != nil {
		return nil, err
	}
	return f, nil
}

func readSnapshot(root, repo, id string) (snapshot, error) {
	var state snapshot
	f, err := openSnapshot(root, repo, id)
	if err != nil {
		return state, err
	}
	defer f.Close()
	return decodeSnapshot(f, id)
}

func decodeSnapshot(f *os.File, id string) (snapshot, error) {
	state, err := readStoredSnapshot(f, id)
	if err != nil {
		return state, err
	}
	if state.ActiveAt == 0 {
		info, err := f.Stat()
		if err != nil {
			return state, err
		}
		state.ActiveAt = info.ModTime().UnixNano()
	}
	return state, nil
}

// Read the whole snapshot so inspection and resume agree on damaged trailing data.
func readStoredSnapshot(f *os.File, id string) (snapshot, error) {
	var state snapshot
	data, err := io.ReadAll(f)
	if err != nil {
		return state, err
	}
	if err := json.Unmarshal(data, &state); err != nil {
		return state, fmt.Errorf("%w: %w", ErrInvalidSessionFormat, err)
	}
	if state.Version > 1 {
		return state, ErrUnsupportedVersion
	}
	if state.Version != 1 || state.Repository == "" || repositoryKey(state.Repository) != filepath.Base(filepath.Dir(f.Name())) {
		return state, ErrInvalidSessionFormat
	}
	if n, _ := state.verifiedTurns(); n != len(state.TurnSeals) {
		return state, fmt.Errorf("%w: saved turn checksum mismatch; use gx session recover %s", ErrInvalidSessionFormat, id)
	}
	if !state.validPermissionHistory() {
		return state, ErrInvalidSessionFormat
	}
	if err := validateCheckpoints(state); err != nil {
		return state, fmt.Errorf("%w: %w", ErrInvalidSessionFormat, err)
	}
	return state, nil
}

// The gateway stores hosted calls and their results as signed replay parts.
func (step *InspectStep) recoveredGatewayResults(m model.Message) {
	messages := m.RecoveredGatewayMessages()
	if len(messages) == 0 {
		return
	}
	index := map[string]int{}
	for _, call := range messages[0].Calls {
		index[call.ID] = len(step.Calls)
		step.Calls = append(step.Calls, InspectCall{ID: call.TranscriptID(), Name: call.Name, Arguments: call.Arguments})
	}
	for _, result := range messages[1:] {
		i, ok := index[result.ToolCallID]
		if !ok {
			continue
		}
		call := &step.Calls[i]
		call.ProviderResult, _ = json.Marshal(result.Content)
		status := "success"
		if result.ToolFailed {
			status = "failure"
		}
		meta := &ResultMetadata{ProviderNative: true, Created: m.SentAtMS, Feedback: []string{}}
		step.Results = append(step.Results, InspectResult{ID: call.ID, Name: call.Name, Output: result.Content, OutputBytes: len(result.Content), StoredBytes: len(result.Content), Status: status, ResultMetadata: meta})
	}
}

// Inspect opens one immutable generation of the snapshot. Opening a Session
// would take its lock, run recovery and change the activity timestamp.
func Inspect(root, repo, id string, tail int) (Detail, error) {
	if strings.Contains(id, "/") {
		return inspectAddress(root, repo, id, tail)
	}
	var result Detail
	s, err := readSnapshot(root, repo, id)
	if errors.Is(err, os.ErrNotExist) {
		return inspectLegacy(root, id, tail)
	}
	if err != nil {
		return result, err
	}
	if s.FXMissingChildLog && len(s.Messages) == 0 {
		return result, os.ErrNotExist
	}
	updated := time.Unix(0, s.ActiveAt).UnixMilli()
	result = Detail{Kind: "session_detail", ID: id, Created: updated, Updated: updated, Language: s.conversationLanguage(), History: []InspectTurn{}}
	if s.Summary != nil {
		result.Created = s.Summary.Created
	}
	operations := make(map[string]Operation, len(s.Operations))
	for _, op := range s.Operations {
		operations[op.Call.ID] = op
	}
	feedback := map[string][]string{}
	resultTimes := map[string]int64{}
	for _, m := range s.Messages {
		if m.Role == "tool" && m.SentAtMS != 0 {
			resultTimes[m.ToolCallID] = m.SentAtMS
		}
		if m.ApprovalFeedbackFor != "" {
			feedback[m.ApprovalFeedbackFor] = append(feedback[m.ApprovalFeedbackFor], m.Content)
		}
	}
	var turn *InspectTurn
	var hasSavedFiles bool
	for i, m := range s.Messages {
		switch m.Role {
		case "user":
			if turn != nil {
				turn.interrupt(operations)
				result.History = append(result.History, *turn)
			}
			turn = &InspectTurn{Kind: "assistant", User: TurnUser{Text: m.Content, workID: m.ChildWorkID, Images: []TurnImage{}}, Execution: &TurnExecution{SchemaVersion: 3, ModelCalls: m.ModelCalls, Steps: []InspectStep{}, Files: []FileEvidence{}, Steering: []InspectSteering{}}}
			hasSavedFiles = m.FileEvidence != nil
			if hasSavedFiles {
				turn.Execution.Files = append(turn.Execution.Files, (*m.FileEvidence)...)
			}
			if m.ImportedInterruption {
				turn.InterruptedTools = &InterruptedTools{Completed: []string{}}
				if d := m.InterruptionDetails; d != nil {
					turn.TerminalReason = d.TerminalReason
					turn.Completed = append(turn.Completed, d.CompletedTools...)
					if d.EmptyReply {
						turn.Assistant = new(string)
					}
				}
			}
			if len(m.WorkspaceCaptures) > 0 {
				turn.Execution.WorkspaceCaptures = append(turn.Execution.WorkspaceCaptures, m.WorkspaceCaptures...)
			}
			for _, im := range m.Images {
				turn.User.Images = append(turn.User.Images, TurnImage{im.Name, im.MediaType})
			}
		case "steering", model.HookContextRole:
			// The resumption notice is public steering. Other hook context stays private.
			if m.Role == model.HookContextRole && m.Content != resumeNotice {
				break
			}
			if turn != nil && m.ApprovalFeedbackFor == "" {
				turn.Execution.Steering = append(turn.Execution.Steering, InspectSteering{Text: m.Content, Prefix: turn.Assistant, After: len(turn.Execution.Steps)})
				turn.Assistant = nil
			}
		case "assistant":
			if turn == nil {
				continue
			}
			if m.InterruptedTool && len(m.Calls) == 1 {
				c := m.Calls[0]
				if turn.InterruptedTools == nil {
					turn.InterruptedTools = &InterruptedTools{Completed: []string{}}
				}
				turn.Call = &InspectCall{ID: c.TranscriptID(), Name: c.Name, Arguments: c.Arguments}
				if op := operations[c.ID]; op.Legacy != nil {
					if string(op.Legacy.ProviderResult) != "null" {
						turn.Call.ProviderResult = op.Legacy.ProviderResult
					}
					turn.Execution.Files = append(turn.Execution.Files, op.Legacy.Files...)
				}
				if m.Content != "" {
					turn.Assistant = &m.Content
				}
				continue
			}
			if len(m.Calls) == 0 && !m.StandaloneResponse {
				if len(m.WorkspaceCaptures) > 0 {
					turn.Execution.WorkspaceCaptures = append(turn.Execution.WorkspaceCaptures, m.WorkspaceCaptures...)
				}
				text := model.JoinedReply(s.Messages, i)
				turn.Assistant = &text
				if m.OutputCut != nil {
					continue
				}
				result.History = append(result.History, *turn)
				turn = nil
				continue
			}
			step := InspectStep{Calls: []InspectCall{}, Results: []InspectResult{}}
			step.recoveredGatewayResults(m)
			if m.Content != "" {
				step.Assistant = &m.Content
			}
			for _, call := range m.Calls {
				step.Calls = append(step.Calls, InspectCall{ID: call.TranscriptID(), Name: call.Name, Arguments: call.Arguments})
				if op, ok := operations[call.ID]; ok && op.Status != "started" {
					if op.Legacy != nil {
						turn.Execution.Files = append(turn.Execution.Files, op.Legacy.Files...)
						step.Calls[len(step.Calls)-1].ProviderResult = op.Legacy.ProviderResult
						result := op.Legacy.InspectResult
						if op.Legacy.ShowPreviewHandle {
							result.Output = op.modelOutput()
						}
						step.Results = append(step.Results, result)
						continue
					}
					if !hasSavedFiles {
						turn.Execution.recordFile(op)
					}
					r := InspectResult{ID: call.ID, Name: call.Name, Status: op.Status, Output: op.Result, OutputBytes: len(op.Result), StoredBytes: len(op.Result)}
					review, err := op.fileReview()
					if err != nil {
						return Detail{}, err
					}
					if notes := feedback[call.ID]; len(notes) > 0 || review != nil || op.CheckpointCommand != nil {
						r.ResultMetadata = &ResultMetadata{Feedback: append([]string{}, notes...), Created: resultTimes[call.ID], Presentation: review}
					}
					switch {
					case op.Status == "completed":
						r.Status = "success"
					case op.Status == "error" || op.Status == "failed" || op.CheckpointCommand != nil:
						r.Status = "failure"
					}
					if saved := op.CheckpointCommand; saved != nil {
						r.OutputBytes, r.StoredBytes = saved.OutputBytes, saved.StoredBytes
						r.Preview, r.Truncated = saved.Preview, saved.Truncated
						if saved.Handle != nil {
							r.Handle = *saved.Handle
						}
					}
					step.Results = append(step.Results, r)
				}
			}
			if len(step.Results) > 1 && operations[step.Results[0].ID].Legacy != nil {
				sort.SliceStable(step.Results, func(i, j int) bool {
					a, b := operations[step.Results[i].ID].Legacy, operations[step.Results[j].ID].Legacy
					return a != nil && (b == nil || a.Order < b.Order)
				})
			}
			turn.Execution.Steps = append(turn.Execution.Steps, step)
		}
		if turn != nil && (m.RuntimeUpdate != "" || m.ContextNote != "" || len(m.BoundaryNotes) > 0) {
			turn.Execution.hasContextNotes = true
		}
		if turn != nil && m.TurnSummary != nil && !m.TurnSummary.FXJournalOrigin {
			turn.CancellationOrigin = m.TurnSummary.CancellationOrigin
		}
		if turn != nil && m.InterruptedReply != "" {
			turn.Assistant = &m.InterruptedReply
		}
	}
	if turn != nil && (s.Interrupted || s.EditorRecovered) {
		turn.interrupt(operations)
		result.History = append(result.History, *turn)
	}
	s.includeFXSummaries(&result)
	result.trimHistory(tail)
	return result, nil
}

func (result *Detail) trimHistory(tail int) {
	result.Total = len(result.History)
	if tail > 0 {
		start := max(0, result.Total-tail)
		result.First = start + 1
		result.History = result.History[start:]
	}
}
