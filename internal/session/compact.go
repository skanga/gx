package session

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"gx/internal/model"
)

// End indexes the first raw message after the checkpoint.
type Checkpoint struct {
	ToolboxChange    string               `json:",omitempty"`
	ToolboxMenu      *model.ToolboxMenu   `json:",omitempty"`
	FX               *fxCheckpoint        `json:",omitempty"`
	RuntimeBase      string               `json:",omitempty"`
	RuntimeUpdate    string               `json:",omitempty"`
	Gateway          *model.GatewayReplay `json:",omitempty"`
	WorkNotes        map[int]string       `json:",omitempty"`
	ToolNotes        map[int]string       `json:",omitempty"`
	Entries          []ledgerEntry        `json:",omitempty"`
	Folded           bool                 `json:",omitempty"`
	KeptGatewayTurns *int                 `json:",omitempty"`
	WithinTurn       bool                 `json:",omitempty"`
	End              int
	Notes            string
}

// SavedToolboxText returns the menu that the restored conversation already saw.
func (s *Session) SavedToolboxText() (string, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if menu := savedToolboxMenu(s.state, len(s.state.Messages)); menu != nil {
		return menu.Text, true
	}
	return "", false
}

func savedToolboxMenu(state snapshot, end int) *model.ToolboxMenu {
	start := 0
	if n := len(state.Checkpoints); n > 0 {
		checkpoint := state.Checkpoints[n-1]
		if menu := checkpoint.ToolboxMenu; menu != nil && len(menu.Text) <= model.MaxToolboxMenuBytes+model.MaxToolboxLeadBytes {
			return checkpoint.ToolboxMenu
		}
		start = checkpoint.End
	}
	for _, m := range state.Messages[start:end] {
		if menu := m.ToolboxMenu; menu != nil && len(menu.Text) <= model.MaxToolboxMenuBytes+model.MaxToolboxLeadBytes {
			return m.ToolboxMenu
		}
	}
	return nil
}

// A fork or recovery reports the history restored for the next request.
// The latest compaction replaces the covered turns with one summary entry.
func (state snapshot) restoredHistoryLen() int {
	if len(state.Checkpoints) == 0 {
		return len(state.TurnSeals)
	}
	end := state.Checkpoints[len(state.Checkpoints)-1].End
	count := 1
	for _, turn := range state.TurnSeals {
		if turn.End > end {
			count++
		}
	}
	return count
}

func validateCheckpoints(state snapshot) error {
	prior := 0
	for i, c := range state.Checkpoints {
		if c.FX != nil {
			if !c.validFX(state, i) {
				return errors.New("invalid fx checkpoint")
			}
			prior = c.End
			continue
		}
		if c.End <= prior || c.End > len(state.Messages) || (strings.TrimSpace(c.Notes) == "" && len(c.Entries) == 0 && len(c.WorkNotes) == 0 && len(c.ToolNotes) == 0) {
			return errors.New("invalid compaction checkpoint")
		}
		for _, e := range c.Entries {
			if !entryStart.MatchString(e.ID+e.Text) || entryID.FindString(e.ID) != e.ID || e.ID == "" {
				return errors.New("invalid compaction entry")
			}
			if _, err := strconv.ParseUint(e.ID[1:], 10, 31); err != nil {
				return errors.New("invalid compaction entry number")
			}
		}
		if c.WithinTurn {
			if !completedCheckpointExchange(state.Messages[:c.End]) {
				return errors.New("checkpoint splits a tool exchange")
			}
		} else if c.End < len(state.Messages) && state.Messages[c.End].Role != "user" {
			return errors.New("checkpoint splits a turn")
		}
		prior = c.End
	}
	return nil
}

// HasRawContext reports whether the newest checkpoint left messages to compact.
func (s *Session) HasRawContext() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	end := 0
	if n := len(s.state.Checkpoints); n > 0 {
		end = s.state.Checkpoints[n-1].End
	}
	return len(s.state.Messages) > end
}

// SwapRequestedCompaction schedules a checkpoint or consumes the pending
// request when name is empty. Repeating the command can reuse its notice.
func (s *Session) SwapRequestedCompaction(name string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	previous := s.requestedCompaction
	s.requestedCompaction = name
	return previous
}

// PrepareGatewayEffort decides once for the active user prompt. A checkpoint
// can remove the update that established the running effort, so decide again
// for that prompt unless the checkpoint kept a step already sent with it.
func (s *Session) PrepareGatewayEffort(asked string, listed []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	i := len(next.Messages) - 1
	for i >= 0 && next.Messages[i].Role != "user" {
		i--
	}
	if i < 0 || !next.TurnRunning {
		return nil
	}
	current := next.Messages[i]
	revision := len(next.Checkpoints) + 1
	if current.EffortRevision == revision {
		return nil
	}
	if current.TurnEffort == "" {
		current.TurnEffort = asked
	}
	start := 0
	var anchor, last string
	if n := len(next.Checkpoints); n > 0 {
		cp := next.Checkpoints[n-1]
		start = cp.End
		if cp.Gateway != nil {
			// Keep the original effort decision with any retained assistant step.
			if current.EffortRevision > 0 {
				for _, m := range next.Messages[max(i+1, cp.End):] {
					if m.Role == "assistant" {
						return nil
					}
				}
			}
			anchor = cp.Gateway.ReasoningAnchor
		}
		if cp.WithinTurn {
			// The active user's prompt follows its checkpoint on the wire.
			// Walk back to it so its saved update counts on subsequent turns.
			for start > 0 {
				start--
				if next.Messages[start].Role == "user" {
					break
				}
			}
		}
	}
	for j := start; j < i; j++ {
		m := next.Messages[j]
		if m.Role != "user" {
			continue
		}
		if anchor == "" {
			anchor = m.TurnEffort
		}
		if slices.Contains(listed, m.EffortUpdate) {
			last = m.EffortUpdate
		}
	}
	if anchor == "" {
		anchor = current.TurnEffort
	}
	current.EffortUpdate = model.GatewayEffortUpdate(listed, anchor, last, current.TurnEffort)
	current.EffortRevision = revision
	next.Messages = slices.Clone(next.Messages)
	next.Messages[i] = current
	return s.saveMetadata(next)
}

// CompactedTurnCalls returns tool identities folded out of the current
// turn's provider request. Previous completed turns stay archived.
func (s *Session) CompactedTurnCalls() []model.Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.state.Checkpoints) == 0 {
		return nil
	}
	checkpoint := s.state.Checkpoints[len(s.state.Checkpoints)-1]
	if !checkpoint.WithinTurn {
		return nil
	}
	start := len(s.state.Messages) - 1
	for start >= 0 && s.state.Messages[start].Role != "user" {
		start--
	}
	if start < 0 || start >= checkpoint.End {
		return nil
	}
	var calls []model.Call
	for _, msg := range s.state.Messages[start+1 : checkpoint.End] {
		calls = append(calls, msg.Calls...)
	}
	return calls
}

func (s *Session) ContextMessages() []model.Message {
	return s.contextMessages(false)
}

// VisionContextMessages restores stable attachment IDs before checkpoints select
// which messages reach a text-only model, including for older saved sessions.
func (s *Session) VisionContextMessages() []model.Message {
	return s.contextMessages(true)
}

func (s *Session) contextMessages(vision bool) []model.Message {
	s.mu.Lock()
	state := s.state
	var catalog []model.Image
	if vision {
		catalog = AttachmentCatalogFor(state.Messages)
		images := catalog
		if len(images) > 0 {
			state.Messages = slices.Clone(state.Messages)
			for i, m := range state.Messages {
				if (m.Role == "user" || m.Role == "steering") && len(m.Images) > 0 {
					state.Messages[i].Images = images[:len(m.Images):len(m.Images)]
					images = images[len(m.Images):]
				}
			}
		}
	}
	history := checkpointHistory(state)
	start := 0
	if n := len(s.state.Checkpoints); n > 0 {
		start = s.state.Checkpoints[n-1].End
	}
	// A checkpoint can replace the message that introduced an image. Keep its
	// authorized ID discoverable on the live turn without reopening the file.
	if start > 0 && len(catalog) > 0 {
		seen := make(map[int]bool)
		for _, group := range [][]model.Message{history, state.Messages[start:]} {
			for _, m := range group {
				if m.Role == "user" || m.Role == "steering" {
					for _, im := range m.Images {
						seen[im.ID] = true
					}
				}
			}
		}
		current := len(state.Messages) - 1
		for current >= 0 && state.Messages[current].Role != "user" {
			current--
		}
		if current >= 0 {
			for _, im := range catalog {
				if !seen[im.ID] && im.DroppedDigest == "" {
					state.Messages[current].Images = append(state.Messages[current].Images, model.Image{ID: im.ID})
				}
			}
			if current < start && len(seen) < len(catalog) {
				history = checkpointHistory(state)
			}
		}
	}
	history = state.appendTurnContext(history, start, len(state.Messages))
	// Older saves record tool failures only in the operation ledger.
	failed := make(map[string]bool)
	hosted := make(map[string]model.Call)
	for _, op := range s.state.Operations {
		// Imported sessions may record who ran the tool only in the result ledger.
		if op.providerExecuted() {
			hosted[op.Call.ID] = op.Call
		}
		if op.Status != "completed" && op.Status != "started" {
			failed[op.Call.ID] = true
		}
	}
	for i, m := range history {
		if len(hosted) > 0 && m.Role == "assistant" {
			for j, c := range m.Calls {
				if prior, ok := hosted[c.ID]; ok && prior.Name == c.Name && prior.Arguments == c.Arguments {
					history[i].Calls[j].ProviderExecuted = true
				}
			}
		}
		if m.Role == "tool" && failed[m.ToolCallID] {
			history[i].ToolFailed = true
		}
	}
	window := s.imageWindow
	s.mu.Unlock()
	s.materializeToolImages(history)
	window.apply(history, state.SuspendedSystem != nil)
	history = model.WithholdDroppedImages(history)
	attachSkillContext(history)
	return history
}

const fxAbortedTurnContext = "<turn_aborted>\nThe previous turn ended before completion. Any tools or commands may have partially executed. Do not continue this request unless the user explicitly asks to continue.\n</turn_aborted>"
const fxResumedRequestPrompt = "<session_resumed>\nfx stopped before the previous turn finished, because it crashed or its window was closed. A tool that was running may have partly run. Check what finished, rerun only what is safe to repeat, and continue the previous request.\n</session_resumed>"

// Native sessions seal interrupted turns separately from their messages.
// Project the same boundary as an imported interruption without changing the
// saved transcript, its digest, or steering within a still-running turn.
func (state *snapshot) appendTurnContext(history []model.Message, start, end int) []model.Message {
	var projected []model.Message
	var operations map[string]Operation
	first, from := 0, start
	for _, seal := range state.TurnSeals {
		if seal.End > end {
			break
		}
		begin := first
		first = seal.End
		if !seal.Interrupted || begin < start || begin >= seal.End {
			continue
		}
		turn := state.Messages[begin:seal.End]
		if turn[0].Role != "user" || turn[0].ImportedInterruption {
			continue
		}
		// Recovery may insert receipts for queued calls after the summary.
		i := len(turn) - 1
		for i > 0 && turn[i].Role == "tool" && turn[i].TurnSummary == nil {
			i--
		}
		summary := turn[i].TurnSummary
		if summary == nil || summary.Failed || summary.CancellationOrigin == "compaction" {
			continue
		}
		if operations == nil && len(turn) > 1 {
			operations = state.operationIndex()
		}
		if projected == nil {
			projected = make([]model.Message, 0, end-start+1)
		}
		projected = append(projected, state.Messages[from:begin]...)
		offset := len(projected)
		projected = append(projected, cancelledBatchContext(turn, operations)...)
		prompt := &projected[offset]
		prompt.ImportedInterruption = true
		prompt.InterruptionDetails = projectCancelledTools(projected[offset:], operations)
		from = seal.End
	}
	messages := state.Messages[from:end]
	if projected != nil {
		messages = append(projected, messages...)
	}
	return appendContext(history, messages, state.Checkpoints)
}

// Match checkpoint replay by separating settled calls from the interrupted
// call. Keep the original ledger intact, including every uncertain outcome.
func cancelledBatchContext(turn []model.Message, operations map[string]Operation) []model.Message {
	i := len(turn) - 1
	for i > 0 && turn[i].Role == "tool" {
		i--
	}
	if len(turn[i].Calls) < 2 {
		return turn
	}
	for _, call := range turn[i].Calls {
		switch operations[call.ID].Status {
		case "uncertain", "started":
			return turn
		}
	}
	split, err := splitStoppedBatches(turn, operations, true)
	if err != nil || len(split) == 0 {
		return turn
	}
	last := split[len(split)-1]
	if last.Role != "assistant" || !last.InterruptedTool {
		return split
	}
	for _, result := range turn[i+1:] {
		if result.ToolCallID == last.Calls[0].ID {
			return append(split, result)
		}
	}
	return turn
}

// A cancelled tool has a receipt too. Count settled calls in request order,
// and put the summary on the last request when its result was interrupted.
func projectCancelledTools(turn []model.Message, operations map[string]Operation) *model.InterruptionDetails {
	info := new(model.InterruptionDetails)
	last := &turn[len(turn)-1]
	for i := range turn {
		request := &turn[i]
		for _, call := range request.Calls {
			op := operations[call.ID]
			switch op.Status {
			case "completed", "success", "error":
				info.CompletedTools = append(info.CompletedTools, call.Name)
			case "cancelled":
				if last.Role != "tool" || last.ToolCallID != call.ID || op.Result == "Interrupted before execution." {
					continue
				}
				request.InterruptedTool = true
				last.InterruptedTool = true
				last.ToolFailed = true
				record := ToolResultRecord{Text: op.Result, CommandResult: op.CommandResult}
				last.Content = record.cancelledOutput("aborted by user")
			}
		}
	}
	return info
}

// The saved turn keeps its interruption boundary. The provider also needs the
// assistant text already shown to the user when it receives a follow-up.
func appendContext(history, messages []model.Message, checkpoints []Checkpoint) []model.Message {
	if n := len(checkpoints); n > 0 && checkpoints[n-1].FX != nil {
		messages = checkpoints[n-1].FX.retained(messages)
	}
	var note string
	left := 0
	var turn uint64
	var stopped *model.InterruptionDetails
	for i, m := range messages {
		if m.Role == "user" {
			m.OpensPromptTurn = true
			stopped = nil
			if m.ImportedInterruption {
				stopped = m.InterruptionDetails
				if stopped == nil {
					stopped = &model.InterruptionDetails{}
				}
			}
		}
		if stopped != nil && m.Role == "assistant" && m.InterruptedTool {
			m.Content = interruptedAssistantContent(m.Content, stopped.CompletedTools, true)
		}
		var recoveredResults []model.Message
		if recovered := m.RecoveredGatewayMessages(); len(recovered) > 0 {
			m, recoveredResults = recovered[0], recovered[1:]
		}
		boundaryNotes := m.BoundaryNotes
		m.BoundaryNotes = nil
		runtimeUpdate := m.RuntimeUpdate
		m.RuntimeBase, m.RuntimeUpdate, m.RuntimeBlocks = "", "", nil
		if n := len(checkpoints); n > 0 && checkpoints[n-1].Gateway != nil {
			writer := checkpoints[n-1].Gateway.Model
			// A retained reply was sent against the old prefix. The block can
			// continue its own model's Gateway replay. Other routes use text.
			if fx := checkpoints[n-1].FX; fx != nil {
				if m.Role == "user" {
					turn++
				}
				if turn <= fx.keptTurns {
					if m.Gateway != nil && m.Gateway.Model != writer {
						m.Gateway = nil
					}
					if m.Chat != nil && m.Chat.Model != writer {
						m.Chat = nil
					}
					if m.Anthropic != nil && m.Anthropic.Model != writer {
						m.Anthropic = nil
					}
					if m.Gemini != nil && m.Gemini.Model != writer {
						m.Gemini = nil
					}
					if m.Codex != nil && m.Codex.Model != writer {
						m.Codex = nil
					}
				}
			} else if m.RequestEstimate == nil || m.RequestEstimate.Checkpoints != n {
				if m.Gateway != nil && m.Gateway.Checkpoints != n && m.Gateway.Model != writer {
					m.Gateway = nil
				}
				if m.Chat != nil && m.Chat.Checkpoints != n {
					m.Chat = nil
				}
				if m.Codex != nil && m.Codex.Checkpoints != n {
					m.Codex = nil
				}
				if m.Gemini != nil && m.Gemini.Checkpoints != n && m.Gemini.Model != writer {
					m.Gemini = nil
				}
				if m.Anthropic != nil && m.Anthropic.Checkpoints != n {
					m.Anthropic = nil
				}
			}
		}
		if m.RequestEstimate != nil && m.RequestEstimate.Checkpoints != len(checkpoints) {
			m.RequestEstimate = nil
		}
		if m.Role == "tool" && m.ContextNote != "" {
			m.Content += "\n\n" + m.ContextNote
			m.ContextNote = ""
		}
		m.WorkspaceCaptures = nil
		m.ModelCalls = nil
		m.SentAtMS = 0
		m.TurnSummary = nil
		if m.Role == model.SummaryRequestRole {
			prompt := model.ToolSummaryPrompt
			if m.OtherFinish != nil {
				prompt = model.EmptyReplyPrompt
			}
			if m.Gateway != nil || m.Gemini != nil || m.Codex != nil || m.Anthropic != nil || m.Chat != nil {
				replay := m.Clone()
				replay.Role, replay.InterruptedReply = "assistant", ""
				history = append(history, replay)
			}
			// The runtime update belongs before the recovery prompt on this boundary.
			if m.OtherFinish != nil && runtimeUpdate != "" {
				history = append(history, runtimeUpdateMessage(runtimeUpdate))
				runtimeUpdate = ""
			}
			m = model.Message{Role: "user", Content: prompt, InterruptedReply: m.InterruptedReply}
		}
		if m.Role == model.StopContinuationRole {
			replay := m.Clone()
			replay.Role, replay.ContextNote, replay.InterruptedReply = "assistant", "", ""
			history = append(history, replay)
			m = model.Message{Role: "user", Content: m.ContextNote, InterruptedReply: m.InterruptedReply}
		}
		if m.Role == model.HookContextRole {
			m.Role = "user"
		}
		if m.Role == "steering" {
			m.Role = "user"
			m.Content = projectSteering(m)
			m.RestoredSteering = false
		}
		partial := m.InterruptedReply
		m.InterruptedReply = ""
		emptyHandoff := m.StandaloneResponse && m.OtherFinish != nil && m.Gateway == nil && strings.Trim(m.Content, " \t\r\n") == ""
		if !emptyHandoff && (m.OutputCut == nil || m.Content != "" || len(m.Calls) > 0) {
			history = appendPromptContext(history, m)
			history = append(history, recoveredResults...)
		}
		if m.OutputCut != nil {
			note = m.CutNote()
			left = len(m.Calls)
		} else if m.Role == "tool" && left > 0 {
			left--
		}
		if note != "" && left == 0 {
			history = append(history, model.Message{Role: "user", Content: note})
			note = ""
		}
		if m.Role == "tool" && m.InterruptedTool && (i+1 == len(messages) || messages[i+1].Content != fxResumedRequestPrompt) {
			history = append(history, model.Message{Role: "user", Content: fxAbortedTurnContext})
		}
		for _, note := range boundaryNotes {
			history = append(history, model.Message{Role: "system", RuntimeNote: true, Content: note.Text})
		}
		if runtimeUpdate != "" {
			history = append(history, runtimeUpdateMessage(runtimeUpdate))
		}
		end := i+1 == len(messages) || messages[i+1].Role == "user"
		closed := stopped != nil && end && (i+1 == len(messages) || messages[i+1].Content != fxResumedRequestPrompt) && !m.InterruptedTool
		if closed {
			partial = interruptedAssistantContent(partial, stopped.CompletedTools, false)
		}
		if partial != "" {
			history = append(history, model.Message{Role: "assistant", Content: partial})
		}
		if closed {
			history = append(history, model.Message{Role: "user", Content: fxAbortedTurnContext})
		}
	}
	return history
}

// The user message owns its hook note on disk. Providers receive a separate
// user-role message immediately after the prompt, including on session replay.
func appendPromptContext(history []model.Message, m model.Message) []model.Message {
	m.ToolboxMenu, m.ToolboxNoted = nil, nil
	m.RuntimeBase, m.RuntimeUpdate, m.RuntimeBlocks = "", "", nil
	note := m.ContextNote
	if m.Role == "user" {
		m.ContextNote = ""
	}
	if recovered := m.RecoveredGatewayMessages(); len(recovered) > 0 {
		return append(history, recovered...)
	}
	history = append(history, m.Clone())
	if m.Role == "user" && note != "" {
		history = append(history, model.Message{Role: "user", Content: note})
	}
	return history
}

func attachSkillContext(history []model.Message) {
	for i := range history {
		history[i].SkillLoad = nil
		if note := history[i].SkillContext; note != "" {
			history[i].Content += "\n\n" + note
			history[i].SkillContext = ""
		}
	}
}

// checkpointHistory preserves the original projection of older sessions until
// a newer checkpoint has explicitly summarized everything that preceded it.
func checkpointHistory(state snapshot) []model.Message {
	var history []model.Message
	first := 0
	for i := len(state.Checkpoints) - 1; i >= 0; i-- {
		if state.Checkpoints[i].Folded {
			first = i
			break
		}
	}
	for i := first; i < len(state.Checkpoints); i++ {
		history = append(history, renderCheckpoint(state, i, true)...)
	}
	return history
}

func renderCheckpoint(state snapshot, index int, archiveReferences bool) []model.Message {
	var history []model.Message
	c := state.Checkpoints[index]
	if c.FX != nil {
		m := fxSummaryMessage(c.Notes)
		if c.Gateway != nil {
			m = model.Message{Role: "assistant", Content: c.FX.blockText, Gateway: c.Gateway, CompactionHandoff: true, ReplayFallback: m.Content}
		}
		history = append(history, m)
		if c.RuntimeUpdate != "" {
			history = append(history, runtimeUpdateMessage(c.RuntimeUpdate))
		}
		return history
	}
	start := 0
	if index > 0 {
		start = state.Checkpoints[index-1].End
	}
	var b strings.Builder
	openUser := -1
	if c.WithinTurn {
		for i := c.End - 1; i >= 0; i-- {
			if state.Messages[i].Role == "user" {
				openUser = i
				break
			}
		}
	}
	if c.Folded && openUser >= 0 && openUser < start {
		m := state.Messages[openUser]
		m.OpensPromptTurn = true
		history = appendPromptContext(history, m)
	}
	if archiveReferences && c.Folded {
		fmt.Fprintf(&b, "Earlier compactions L1 through L%d are available with read_tool_result. Search by text or open a record by ID.\n", index)
	}
	turns, tools := 0, 0
	for _, m := range state.Messages[:c.End] {
		if m.Role == "user" {
			turns++
		}
		tools += len(m.Calls)
	}
	if archiveReferences && turns > 0 {
		fmt.Fprintf(&b, "Saved turns M1 through M%d", turns)
		if tools > 0 {
			fmt.Fprintf(&b, " and tool calls T1 through T%d", tools)
		}
		b.WriteString(" are available with read_tool_result. Search by text or open a record by ID.\n")
	}
	turn, tool := 0, 0
	for _, m := range state.Messages[:start] {
		if m.Role == "user" {
			turn++
		}
		tool += len(m.Calls)
	}
	if start < c.End && state.Messages[start].Role != "user" && c.WorkNotes[turn] != "" {
		fmt.Fprintf(&b, "Assistant %d, in between: %s\n", turn, c.WorkNotes[turn])
	}
	for i, m := range state.Messages[start:c.End] {
		if m.Role == "user" {
			turn++
			if note := c.WorkNotes[turn]; note != "" {
				fmt.Fprintf(&b, "Assistant %d, in between: %s\n", turn, note)
			}
		}
		if start+i == openUser {
			m.OpensPromptTurn = true
			history = appendPromptContext(history, m)
			continue
		}
		switch {
		case m.Role == model.StopContinuationRole:
			fmt.Fprintf(&b, "assistant: %s\n%s\n", m.Content, m.ContextNote)
		case m.Role == "user", m.Role == "steering", m.Role == model.HookContextRole, m.Role == "assistant" && len(m.Calls) == 0:
			fmt.Fprintf(&b, "%s: %s\n", m.Role, m.Content)
		case m.Role == "tool":
			handle := m.ToolImageHandle
			if handle == "" {
				handle = ResultHandle(m.Content)
			}
			fmt.Fprintf(&b, "Tool result %s: %s\n", m.ToolCallID, handle)
		default:
			for _, call := range m.Calls {
				tool++
				fmt.Fprintf(&b, "Tool call %s: %s", call.ID, call.Name)
				if note := c.ToolNotes[tool]; note != "" {
					fmt.Fprintf(&b, " (T%d): %s", tool, note)
				}
				b.WriteByte('\n')
			}
		}
		if m.InterruptedReply != "" {
			fmt.Fprintf(&b, "Interrupted assistant reply: %s\n", m.InterruptedReply)
		}
	}
	entries := c.Entries
	if c.Folded {
		entries = visibleEntries(state.Checkpoints[:index+1])
	}
	writeEntries(&b, entries)
	if c.Notes != "" {
		b.WriteString("Work summary: " + c.Notes)
	}
	checkpoint := model.Message{Role: "assistant", Content: b.String(), Gateway: c.Gateway, CompactionHandoff: true}
	if c.WithinTurn {
		// The active user prompt follows the handoff on continuation.
		history = slices.Insert(history, 0, checkpoint)
	} else {
		history = append(history, checkpoint)
	}

	if c.ToolboxChange != "" {
		history = append(history, model.Message{Role: "system", RuntimeNote: true, Content: c.ToolboxChange})
	}
	if c.RuntimeUpdate != "" {
		history = append(history, runtimeUpdateMessage(c.RuntimeUpdate))
	}
	return history
}

// NeedsReasoningRefold finds retained reasoning written before the current
// summary. Older saves may identify its checkpoint only in the usage record.
func (s *Session) NeedsReasoningRefold() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.state.Checkpoints)
	if n == 0 || s.state.Checkpoints[n-1].Gateway != nil {
		return false
	}
	cut := s.state.Checkpoints[n-1]
	retained := s.state.Messages[cut.End:]
	if cut.FX != nil {
		if !strings.HasPrefix(cut.Notes, "fx-compactor-v1\n") && !strings.HasPrefix(cut.Notes, "<context_handoff>") {
			return false
		}
		retained = cut.FX.retained(retained)
	}
	for _, m := range retained {
		checkpoint, bound := boundReplayCheckpoint(m)
		if bound && checkpoint != n && (m.RequestEstimate == nil || m.RequestEstimate.Checkpoints != n) {
			return true
		}
	}
	return false
}

func boundReplay(m model.Message) bool {
	_, ok := boundReplayCheckpoint(m)
	return ok
}

func boundReplayCheckpoint(m model.Message) (int, bool) {
	if r := m.Gateway; r != nil {
		return r.Checkpoints, model.BindsReasoning(r.Model)
	}
	if r := m.Chat; r != nil {
		return r.Checkpoints, model.BindsReasoning(r.Model)
	}
	if r := m.Gemini; r != nil && len(r.Thoughts) > 0 {
		return r.Checkpoints, model.BindsReasoning(r.Model)
	}
	if r := m.Anthropic; r != nil && len(r.Blocks) > 0 {
		return r.Checkpoints, model.BindsReasoning(r.Model)
	}
	if r := m.Codex; r != nil && (len(r.Items) > 0 || r.Parts != "") {
		return r.Checkpoints, model.BindsReasoning(r.Model)
	}
	return 0, false
}

// A zero retention forces the cut past the last completed exchange after a
// provider overflow. Otherwise prefer whole turns, then keep the newest exchange.
func (s *Session) CompactionWindow(keep int, foldAll bool) (start, end int, older []model.Message) {
	return s.compactionWindow(keep, foldAll, false)
}

// ProviderCompactionWindow projects the previous checkpoints and the raw
// prefix ending before the retained user turn or after the active turn's last result.
func (s *Session) ProviderCompactionWindow(keep int) (int, int, []model.Message) {
	return s.compactionWindow(keep, false, true)
}

func (s *Session) compactionWindow(keep int, foldAll, providerBlock bool) (start, end int, older []model.Message) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if n := len(s.state.Checkpoints); n > 0 {
		start = s.state.Checkpoints[n-1].End
	}
	var turns []int
	for i, m := range s.state.Messages[start:] {
		if m.Role == "user" {
			turns = append(turns, start+i)
		}
	}
	raw := s.state.Messages
	switch {
	case keep == 0 && len(raw) > start && completedExchange(raw):
		end = len(raw)
	case keep == 0 && len(turns) > 0:
		end = turns[len(turns)-1]
	case len(turns) >= 2:
		end = turns[max(1, len(turns)-max(1, keep))]
	case providerBlock:
		// The provider reads the entire active request. A retained batch
		// would replay work already inside the block.
		if completedCheckpointExchange(raw[start:]) {
			end = len(raw)
		}
	default:
		// A cut immediately before the most recent tool batch keeps every
		// request paired with its results in both provider conversations.
		for i := len(raw) - 1; i > start; i-- {
			if raw[i].Role == "assistant" && len(raw[i].Calls) > 0 && completedExchange(raw[:i]) {
				end = i
				break
			}
		}
	}
	// A local summary changes the prefix of every retained reply. Archive
	// completed turns and tool exchanges together when any kept replay binds.
	if !providerBlock && (foldAll || end > start && slices.ContainsFunc(raw[end:], boundReplay)) {
		end = len(raw)
		// Steering queued after the last completed exchange belongs to the
		// open turn. Leave that input available for the next request.
		for end > start && (raw[end-1].Role == "steering" || raw[end-1].Role == model.HookContextRole) {
			end--
		}
		if end > start && !raw[end-1].EndsTurn() && !completedExchange(raw[:end]) {
			end = start
			if len(turns) > 0 {
				end = turns[len(turns)-1]
			}
		}
	}
	if end <= start {
		return start, start, nil
	}
	if providerBlock {
		older = s.state.appendTurnContext(checkpointHistory(s.state), start, end)
		attachSkillContext(older)
		return start, end, older
	}
	if raw[start].Role != "user" {
		for i := start - 1; i >= 0; i-- {
			if raw[i].Role == "user" {
				m := raw[i]
				m.OpensPromptTurn = true
				older = appendPromptContext(older, m)
				break
			}
		}
	}
	if start > 0 && !s.memory {
		older = append([]model.Message{{Role: "assistant", Content: fmt.Sprintf("Earlier compaction (saved as L%d). Include its outstanding goals, decisions and status in the new summary.\n%s", len(s.state.Checkpoints), ledgerText(s.state, len(s.state.Checkpoints)-1))}}, older...)
	}
	older = s.state.appendTurnContext(older, start, end)
	attachSkillContext(older)
	return start, end, older
}

func (s *Session) SaveCheckpoint(start, end int, notes string, follow CompactionFollowUp, extra string) error {
	return s.saveCheckpoint(start, end, notes, follow, extra, nil)
}

func (s *Session) SaveGatewayCheckpoint(start, end int, reply model.Message) error {
	if reply.Gateway == nil || reply.Gateway.Model == "" || len(reply.Gateway.Parts) != 1 {
		return errors.New("missing gateway compaction block")
	}
	notes := strings.TrimSpace(reply.Content)
	if notes == "" {
		notes = "Conversation compacted by " + reply.Gateway.Model + "."
	}
	return s.saveCheckpoint(start, end, notes, CompactionFollowUp{}, "", reply.Gateway)
}

func (s *Session) saveCheckpoint(start, end int, notes string, follow CompactionFollowUp, extra string, block *model.GatewayReplay) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	prior := 0
	if n := len(next.Checkpoints); n > 0 {
		prior = next.Checkpoints[n-1].End
	}
	if start != prior {
		return errors.New("session compaction window changed")
	}
	if end <= start || end > len(next.Messages) {
		return errors.New("invalid compaction range")
	}
	atTurnStart := end < len(next.Messages) && next.Messages[end].Role == "user"
	sources := compactionSources(next, start, end)
	rest, works, tools := splitWorkNotes(notes, sources)
	summary, proposed := splitLedger(rest)
	if extra != "" {
		restMore, workMore, toolMore := splitWorkNotes(extra, sources)
		for n, text := range workMore {
			if follow.missing[n] && works[n] == "" {
				works[n] = text
			}
		}
		for n, text := range toolMore {
			if tools[n] == "" {
				tools[n] = text
			}
		}
		moreSummary, moreEntries := splitLedger(restMore)
		if earlier := earlierSummary(moreSummary); follow.earlier && earlier != "" {
			summary = strings.TrimSpace(summary + "\nEarlier: " + earlier)
		}
		proposed = append(proposed, moreEntries...)
	}
	entries := numberEntries(next.Checkpoints, proposed)
	checkLedgerEntries(next, end, entries, sources)
	if summary == "" && len(entries) == 0 && len(works) == 0 && len(tools) == 0 {
		if len(proposed) > 0 {
			summary = "No new ledger entries."
		} else {
			summary = notes
		}
	}
	withinTurn := !atTurnStart && (next.Messages[end-1].Role == "tool" || block != nil && completedCheckpointExchange(next.Messages[:end]))
	checkpoint := Checkpoint{Gateway: block, End: end, Notes: summary, Entries: entries, WorkNotes: works, ToolNotes: tools, Folded: start > 0 && (!s.memory || block != nil), WithinTurn: withinTurn}
	if block != nil {
		kept := 0
		for _, m := range next.Messages[end:] {
			if m.Role == "user" {
				kept++
			}
		}
		if withinTurn && end < len(next.Messages) && next.Messages[end].Role != "user" {
			kept++
		}
		checkpoint.KeptGatewayTurns = &kept
	}
	base, latest := runtimeHistory(next)
	checkpoint.ToolboxMenu = savedToolboxMenu(next, end)
	checkpoint.RuntimeBase = base
	if block == nil {
		checkpoint.RuntimeBase = latest
	}
	next.RequestRetry = nil
	next.Checkpoints = append(slices.Clone(next.Checkpoints), checkpoint)
	if err := validateCheckpoints(next); err != nil {
		return err
	}
	return s.saveMetadata(next)
}

// Steering and hook context following the last result can belong to the
// active request a Gateway checkpoint covers.
func completedCheckpointExchange(messages []model.Message) bool {
	end := len(messages)
	for end > 0 && (messages[end-1].Role == "steering" || messages[end-1].Role == model.HookContextRole) {
		end--
	}
	return completedExchange(messages[:end])
}

// completedExchange checks that a checkpoint ends after all results of one
// assistant tool batch, including when the provider requested multiple tools.
func completedExchange(messages []model.Message) bool {
	end := len(messages)
	for end > 0 && messages[end-1].Role == model.HookContextRole {
		end--
	}
	i := end
	for i > 0 && messages[i-1].Role == "tool" {
		i--
	}
	if i == 0 || i == end {
		return false
	}
	calls := messages[i-1].Calls
	if messages[i-1].Role != "assistant" || len(calls) != end-i {
		return false
	}
	for j, call := range calls {
		if call.ID != messages[i+j].ToolCallID {
			return false
		}
	}
	return true
}

func interruptedAssistantContent(partial string, completed []string, withCall bool) string {
	trailer := "The previous response ended before completion."
	if len(completed) > 0 {
		unit := "tool calls"
		if len(completed) == 1 {
			unit = "tool call"
		}
		trailer = fmt.Sprintf("Interrupted by user after completing %d %s: %s.", len(completed), unit, strings.Join(completed, ", "))
	} else if withCall {
		return partial
	}
	if partial == "" {
		return trailer
	}
	return partial + "\n\n" + trailer
}
