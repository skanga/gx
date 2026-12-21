// Package model contains the provider-independent conversation and tool types.
package model

import (
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
)

var ErrContextOverflow = errors.New("request exceeds the model context window")

type Usage struct {
	Input      *int64 `json:"input_tokens"`
	Output     *int64 `json:"output_tokens"`
	CacheRead  *int64 `json:"cache_read_tokens,omitempty"`
	CacheWrite *int64 `json:"cache_write_tokens,omitempty"`
	Reasoning  *int64 `json:"reasoning_tokens,omitempty"`
}

// Image holds a snapshot so resumed turns do not depend on the original file.
type Image struct {
	Name, MediaType, Base64 string
	LocalPath               string `json:",omitempty"` // A user-selected file whose folder supplies project rules.
	StoredDigest            string `json:",omitempty"` // Verified image bytes written to an embedding host's store.
	DroppedDigest           string `json:",omitempty"` // SHA-256 of an image fx removed from its retained window.
	SourceRef               string `json:",omitempty"` // Opaque editor reference for retrieving the original image.
	SavedPath               string `json:"-"`          // Absolute location on the outbound request copy.
	Width                   uint32 `json:",omitempty"`
	Height                  uint32 `json:",omitempty"`
	ID                      int    `json:",omitempty"`
}

func (img Image) Placeholder() string {
	return "[Image #" + strconv.Itoa(img.ID) + "]"
}

// ImagePlaceholdersOnly reports whether each attachment appears once, in order.
func ImagePlaceholdersOnly(text string, images []Image) bool {
	for i, img := range images {
		line, rest, more := strings.Cut(text, "\n")
		if img.ID <= 0 || line != img.Placeholder() || more != (i+1 < len(images)) {
			return false
		}
		text = rest
	}
	return len(images) > 0
}

// RequestEstimate measures the input of the provider call that produced a reply.
type RequestEstimate struct {
	Checkpoints                    int `json:",omitempty"`
	Connection, Model, ImageDigest string
	Bytes, TextTokens              uint64
}

// SummaryRequestRole marks a blank provider reply that prompted a follow-up
// in the same turn. Its replay data and usage belong to the original reply.
const SummaryRequestRole = "summary_request"

// HookContextRole stores provider-facing hook guidance within an existing turn.
const HookContextRole = "hook_context"

// StopContinuationRole retains an assistant reply and the hook note that continued its turn.
const StopContinuationRole = "stop_continuation"
const EmptyReplyPrompt = "Your last reply had no text and no tool call. Continue the task: call the next tool you need, or give your final answer."
const ToolSummaryPrompt = "Summarize what you just did."

// SkillSpan identifies a picker-bound reference by byte offset in the original prompt.
// SkillLoadNotice is presentation metadata for the prompt that requested skills.
type SkillLoadNotice struct {
	Summary string
	Details string `json:",omitempty"`
}

type SkillSpan struct {
	Start     int
	Name      string
	Path      string
	OwnsSpace bool `json:",omitempty"`
}

func (s SkillSpan) Matches(text string) bool {
	return s.Start >= 0 && s.Start < len(text) && s.Name != "" && strings.HasPrefix(text[s.Start:], "$"+s.Name)
}

type GeminiThought struct {
	Signature, Summary string
	SummaryParts       []string `json:",omitempty"`
	OmitSummary        bool     `json:",omitempty"`
}

type GeminiReplay struct {
	Checkpoints int `json:",omitempty"`
	Model       string
	Thoughts    []GeminiThought
}

type GatewayReplay struct {
	RecoveredIDs    []string          `json:"recovered_ids,omitempty"`
	Checkpoints     int               `json:"checkpoints,omitempty"`
	ReasoningAnchor string            `json:"reasoning_anchor,omitempty"`
	Model           string            `json:"model,omitempty"`
	Parts           []json.RawMessage `json:"parts"`
	Continue        bool              `json:"continue,omitempty"`
}

type TurnSelection struct {
	Provider, Model, Effort string
	Fast, Ultrafast         bool
}

func (s TurnSelection) Speed() string {
	if s.Ultrafast {
		return "ultrafast"
	}
	if s.Fast {
		return "fast"
	}
	return "normal"
}

// BoundaryNote carries fx instructions delivered immediately after a prompt or tool step.
type BoundaryNote struct {
	Text    string       `json:"text"`
	Sources []NoteSource `json:"sources"`
}

type NoteSource struct {
	Path  string `json:"path"`
	Stamp uint64 `json:"stamp"`
}

const MaxToolboxMenuBytes = 32 << 10
const MaxToolboxLeadBytes = 512

type ToolboxMenu struct {
	Text        string `json:"text"`
	EntriesHash uint64 `json:"entries_hash"`
}

type ToolboxNoted struct {
	EntriesHash     uint64 `json:"entries_hash"`
	CompactionCount uint64 `json:"compaction_count"`
}

type FileEvidence struct {
	Path         string  `json:"path"`
	NewPath      *string `json:"new_path"`
	CallID       string  `json:"tool_call_id"`
	Tool         string  `json:"tool_name"`
	Action       string  `json:"action"`
	Status       string  `json:"status"`
	FullFileView bool    `json:"model_view_covers_full_file"`
	Stale        bool    `json:"stale"`
}

type Message struct {
	// Byte offsets ending stable instruction blocks in an outbound system message.
	CacheBreaks          [2]int         `json:"-"`
	ToolboxMenu          *ToolboxMenu   `json:",omitempty"`
	ToolboxNoted         *ToolboxNoted  `json:",omitempty"`
	BoundaryNotes        []BoundaryNote `json:",omitempty"`
	SteeringRulesChecked bool           `json:",omitempty"`
	RuntimeBlocks        []string       `json:",omitempty"` // Original fx system-message boundaries.
	RuntimeBase          string         `json:",omitempty"` // Frozen instructions captured at this boundary.
	RuntimeUpdate        string         `json:",omitempty"` // Later instructions applied after this boundary.
	RuntimeNote          bool           `json:"-"`          // In-conversation system note projected for the provider.
	// Gateway GPT turns retain their effort decision across retries and resume.
	ClientTurnID   string `json:",omitempty"`
	TurnEffort     string `json:",omitempty"`
	EffortUpdate   string `json:",omitempty"`
	EffortRevision int    `json:",omitempty"` // One plus the checkpoint count at the decision.

	ReplayFallback       string            `json:"-"` // Rendered fx checkpoint for a different provider or model.
	CompactionHandoff    bool              `json:"-"` // Checkpoint projected into the active conversation.
	Gemini               *GeminiReplay     `json:",omitempty"`
	Gateway              *GatewayReplay    `json:",omitempty"`
	ApprovalFeedbackFor  string            `json:",omitempty"`
	ParentFeedbackID     string            `json:",omitempty"` // Parent tool call that supplied feedback to the running child.
	ChildWorkID          string            `json:",omitempty"` // Parent tool call that started this child turn.
	ParentAuthored       bool              `json:",omitempty"` // Delegated task, distinct from a human typing directly to a child.
	ChildMail            bool              `json:",omitempty"` // Child-authored steering retains its untrusted message frame.
	TurnSummary          *TurnSummary      `json:",omitempty"`
	SentAtMS             int64             `json:",omitempty"` // Local transcript metadata for user and steering messages.
	FileEvidence         *[]FileEvidence   `json:",omitempty"` // An imported turn may explicitly record zero files.
	WorkspaceCaptures    []json.RawMessage `json:",omitempty"`
	ModelCalls           []CallRecord      `json:",omitempty"`
	GenerationID         string            `json:",omitempty"`
	RequestedModel       string            `json:",omitempty"`
	UltrafastUnconfirmed bool              `json:",omitempty"`
	UltrafastServed      bool              `json:"-"`
	ServedBy             string            `json:",omitempty"`
	ServedModel          string            `json:",omitempty"`
	InterruptedTool      bool              `json:",omitempty"` // Call or synthetic failure at the end of an interrupted fx turn.
	OtherFinish          *string           `json:",omitempty"` // Gateway returned "other". The value is the bounded provider reason.
	DuplicateHostedStep  bool              `json:"-"`          // All hosted results already belong to this turn.
	StandaloneResponse   bool              `json:",omitempty"` // An assistant step before the final reply in the same turn.
	OutputCut            *OutputCut        `json:",omitempty"`
	ReviewFeedback       bool              `json:",omitempty"` // This failure came from the permission reviewer.
	ToolFailed           bool              `json:",omitempty"`
	Anthropic            *AnthropicReplay  `json:",omitempty"`
	RequestEstimate      *RequestEstimate  `json:",omitempty"`
	RestoredSteering     bool              `json:",omitempty"` // Saved fx updates retain their original sender and framing.
	// ImportedInterruption preserves the completed-tool list from an fx interruption.
	ImportedInterruption bool                 `json:",omitempty"`
	InterruptionDetails  *InterruptionDetails `json:",omitempty"`

	// TranscriptInterruption is the display status of a sealed interrupted turn.
	TranscriptInterruption string `json:"-"`

	// InterruptedReply is the streamed response following this message when a turn stopped.
	InterruptedReply string           `json:",omitempty"`
	SkillSpans       []SkillSpan      `json:",omitempty"`
	SkillLoad        *SkillLoadNotice `json:",omitempty"`
	SkillContext     string           `json:",omitempty"` // Snapshot attached to the user message sent to the provider.
	ContextNote      string           `json:",omitempty"` // Local hook or tool guidance projected into provider history.
	OpensPromptTurn  bool             `json:"-"`          // Distinguishes the original user prompt from projected steering and recovery notes.
	ToolTextLimit    uint64           `json:"-"`          // Request limit shared by the tool preview and any image notice.
	ToolImageHandle  string           `json:",omitempty"`
	Images           []Image          `json:",omitempty"`
	Usage            *Usage           `json:",omitempty"`
	Role             string
	Content          string
	ToolCallID       string
	Calls            []Call
	Chat             *ChatReplay  `json:",omitempty"`
	Codex            *CodexReplay `json:",omitempty"`
}

func (m Message) EndsTurn() bool {
	return m.Role == "assistant" && len(m.Calls) == 0 && m.OutputCut == nil && !m.StandaloneResponse
}

// IsForkPrompt indicates that a user or parent agent opened the turn.
func (m Message) IsForkPrompt() bool {
	return m.Role == "user" && !m.ChildMail
}

// IsHumanPrompt excludes agent messages that use the user role for scheduling.
func (m Message) IsHumanPrompt() bool {
	return m.Role == "user" && !m.ParentAuthored && !m.ChildMail && m.ParentFeedbackID == "" && !m.RuntimeNote && !m.CompactionHandoff
}

type ChatReplay struct {
	FXBinding             string `json:",omitempty"`
	Binding, Model, Parts string
	CallIDs               []string
	Checkpoints           int `json:",omitempty"`
}

type AnthropicReplay struct {
	FXBinding         string `json:",omitempty"`
	Connection, Model string
	Checkpoints       int `json:",omitempty"`
	Blocks            []ThinkingBlock
}
type ThinkingBlock struct {
	Redacted        bool `json:",omitempty"`
	Text, Signature string
}

// CodexReplay carries opaque reasoning only between turns on the same endpoint and model.
type CodexReplay struct {
	FXBinding           string `json:",omitempty"`
	Parts               string `json:",omitempty"` // Ordered Responses items with reasoning and message phases.
	Checkpoints         int    `json:",omitempty"` // Number of checkpoints preceding this reply.
	EndpointHash, Model string
	Items               []ReasoningItem
}
type ReasoningItem struct {
	ID        string             `json:"id,omitempty"`
	Encrypted string             `json:"encrypted_content"`
	Summary   []ReasoningSummary `json:"summary"`
}
type ReasoningSummary struct {
	Type string `json:"type"`
	Text string `json:"text"`
}

// Clone copies the mutable parts of a message before it crosses the session boundary.
func (m Message) Clone() Message {
	if m.ToolboxMenu != nil {
		menu := *m.ToolboxMenu
		m.ToolboxMenu = &menu
	}
	if m.ToolboxNoted != nil {
		noted := *m.ToolboxNoted
		m.ToolboxNoted = &noted
	}
	m.RuntimeBlocks = slices.Clone(m.RuntimeBlocks)
	m.BoundaryNotes = slices.Clone(m.BoundaryNotes)
	for i := range m.BoundaryNotes {
		m.BoundaryNotes[i].Sources = slices.Clone(m.BoundaryNotes[i].Sources)
	}
	if m.OtherFinish != nil {
		reason := *m.OtherFinish
		m.OtherFinish = &reason
	}
	if m.Gemini != nil {
		r := *m.Gemini
		r.Thoughts = slices.Clone(r.Thoughts)
		for i := range r.Thoughts {
			r.Thoughts[i].SummaryParts = slices.Clone(r.Thoughts[i].SummaryParts)
		}
		m.Gemini = &r
	}
	if m.Gateway != nil {
		g := *m.Gateway
		g.RecoveredIDs = slices.Clone(g.RecoveredIDs)
		g.Parts = slices.Clone(g.Parts)
		for i := range g.Parts {
			g.Parts[i] = slices.Clone(g.Parts[i])
		}
		m.Gateway = &g
	}
	if m.TurnSummary != nil {
		summary := *m.TurnSummary
		m.TurnSummary = &summary
	}
	if m.FileEvidence != nil {
		files := slices.Clone(*m.FileEvidence)
		for i, file := range files {
			if file.NewPath != nil {
				newPath := *file.NewPath
				files[i].NewPath = &newPath
			}
		}
		m.FileEvidence = &files
	}
	m.WorkspaceCaptures = slices.Clone(m.WorkspaceCaptures)
	for i := range m.WorkspaceCaptures {
		m.WorkspaceCaptures[i] = slices.Clone(m.WorkspaceCaptures[i])
	}
	m.ModelCalls = slices.Clone(m.ModelCalls)
	for i, r := range m.ModelCalls {
		m.ModelCalls[i] = r.Clone()
	}
	if m.RequestEstimate != nil {
		v := *m.RequestEstimate
		m.RequestEstimate = &v
	}
	if m.SkillLoad != nil {
		report := *m.SkillLoad
		m.SkillLoad = &report
	}
	m.SkillSpans = slices.Clone(m.SkillSpans)
	m.Images = slices.Clone(m.Images)
	m.Calls = slices.Clone(m.Calls)
	if m.Usage != nil {
		u := *m.Usage
		for _, field := range []**int64{&u.Input, &u.Output, &u.CacheRead, &u.CacheWrite, &u.Reasoning} {
			if *field != nil {
				v := **field
				*field = &v
			}
		}
		m.Usage = &u
	}
	if m.OutputCut != nil {
		cut := *m.OutputCut
		m.OutputCut = &cut
	}
	if m.Chat != nil {
		r := *m.Chat
		r.CallIDs = slices.Clone(r.CallIDs)
		m.Chat = &r
	}
	if m.Anthropic != nil {
		replay := *m.Anthropic
		replay.Blocks = slices.Clone(replay.Blocks)
		m.Anthropic = &replay
	}
	if m.Codex != nil {
		replay := *m.Codex
		replay.Items = slices.Clone(replay.Items)
		for i := range replay.Items {
			replay.Items[i].Summary = slices.Clone(replay.Items[i].Summary)
		}
		m.Codex = &replay
	}
	return m
}

type Call struct {
	ID, Name, Arguments string
	ProvisionalID       string `json:"-"`          // Stream identity before resolving a reused call ID.
	ImportedID          string `json:",omitempty"` // Original fx ID when multiple steps used it.
	MCPServer           string `json:",omitempty"` // Display identity from the catalog at execution time.
	MCPTool             string `json:",omitempty"`
	MCPTitle            string `json:",omitempty"`
	MCPFailureCause     string `json:"-"`          // Display-only diagnostic for a finished call.
	ProviderExecuted    bool   `json:",omitempty"` // The provider ran this historical call and supplied its result.
	OriginalControlArgs string `json:",omitempty"` // Submitted shell-control arguments before action inference or unwrapping.
	GatewayRepeatOf     string `json:",omitempty"` // Prior call ID sent back to the provider; ID identifies this ledger entry.
	HostedName          string `json:"-"`
	ArgumentError       string `json:",omitempty"`
}

// TranscriptID is the identifier visible in the source conversation.
func (c Call) TranscriptID() string {
	if c.ImportedID != "" {
		return c.ImportedID
	}
	return c.ID
}

type Tool struct {
	GatewayID         string `json:",omitempty"`
	Name, Description string
	Parameters        map[string]any
}
type Edit struct {
	Path, Before, After string
	Created             bool
}

// Unchanged reports a request that leaves an existing file intact.
func (e *Edit) Unchanged() bool { return e != nil && !e.Created && e.Before == e.After }

func (u *Usage) Add(v *Usage) {
	if v == nil {
		return
	}
	addCount(&u.Input, v.Input)
	addCount(&u.Output, v.Output)
	addCount(&u.CacheRead, v.CacheRead)
	addCount(&u.CacheWrite, v.CacheWrite)
	addCount(&u.Reasoning, v.Reasoning)
}
func addCount(total **int64, count *int64) {
	if count != nil {
		if *total == nil {
			*total = new(int64)
		}
		if *count > math.MaxInt64-**total {
			**total = math.MaxInt64
		} else {
			**total += *count
		}
	}
}
