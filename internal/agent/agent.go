// Package agent runs one model turn at a time and records its tool decisions.
package agent

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"gx/internal/debugtrace"
	"gx/internal/mcp"
	"gx/internal/mcpbridge"
	"gx/internal/model"
	"gx/internal/netdiag"
	"gx/internal/permissions"
	"gx/internal/profile"
	"gx/internal/promptcache"
	"gx/internal/provider"
	"gx/internal/reviewrecord"
	"gx/internal/runner"
	"gx/internal/session"
	"gx/internal/workspace"
)

// Keep the model-facing built-ins in fx registry order. Editor tools follow them
// in the order supplied by the client.
var advertisedToolOrder = []string{
	"read_file", "glob_files", "grep_files", "edit_file", "write_file", "shell",
	"monitor", "subagent", "toolbox", "ask_user_question", "web_fetch", "web_search",
	"install_skill", "read_tool_result", "vision",
}

func toolRank(tool model.Tool) int {
	name := tool.Name
	if tool.GatewayID != "" {
		name = "web_search"
	}
	if i := slices.Index(advertisedToolOrder, name); i >= 0 {
		return i
	}
	return len(advertisedToolOrder)
}

type Provider interface {
	Turn(context.Context, []model.Message, []model.Tool, func(string)) (model.Message, error)
}

const codingGuidance = " Inspect relevant files, use the available tools to make requested changes, and verify the result. Follow applicable AGENTS.md instructions."

const defaultSystemPrompt = "You are gx, a terminal coding agent." + codingGuidance

var hookTurnNumber atomic.Uint64

var ErrTurnCrashLoop = errors.New("This turn crashed gx three times, so gx stopped it. Send a message to go on.")

var ErrUserInterrupt = errors.New("user interrupted turn")

var ErrTurnYielded = errors.New("turn yielded")

var ErrSessionClosing = errors.New("session closing")
var ErrUserQuit = fmt.Errorf("user quit: %w", ErrSessionClosing)

var ErrStepLimit = errors.New("Agent step limit reached; continue with a follow-up prompt if needed.")

var ErrApprovalUnavailable = permissions.ErrApprovalUnavailable

type FileApproval struct {
	Edit *model.Edit `json:"-"`
	session.EditSummary
	Patch, Question string
}

type ApprovalPrompt struct {
	SetFeedback   func(string) `json:"-"`
	Observer      TurnObserver `json:"-"`
	AgentName     string
	Call          model.Call
	Explanation   string
	Text          string
	Label         string
	SessionScope  string
	RevealOnly    bool
	CommandTarget string        `json:"-"`
	CommandRunner string        `json:"-"`
	MCPCall       bool          `json:"-"`
	FileReview    *FileApproval `json:"-"`
}

// UpdateRestart coordinates an interactive reload with a foreground agent.
type UpdateRestart interface {
	Pending() bool
	Requested() <-chan struct{}
	Paused(string) bool
	Pause(context.Context, string, <-chan struct{}, func() error) error
}

// ObservedModelRequest describes the request before the provider serializes it.
type ObservedModelRequest struct {
	Model, Purpose, ParentCallID, ToolChoice string
	History                                  []model.Message
	Tools                                    []model.Tool
}

// TurnObserver receives events on the goroutine running one agent turn.
type TurnObserver interface {
	BeginStep(uint64)
	MCPObserver() mcp.Observer
	BeginTool(call model.Call, rerun bool)
	EndTool(call model.Call, status, output, errorName string, usage *model.Usage)
	ToolResult(model.Call, string, string)
	BeginPermission(model.Call)
	EndPermission(model.Call, string, error)
	BeginApproval(callID, label string, externalID uint64) uint64
	EndApproval(id uint64, outcome string, err error)
	BeginModel(ObservedModelRequest) uint64
	ModelAdmitted(id uint64)
	ModelOutputStarted(id uint64)
	EndModel(id uint64, record model.CallRecord, reply model.Message)
	Delegation(callID, childID, workID, operationID, phase string)
	End(outcome string)
}

type Agent struct {
	Journal           func(kind string, data any) error
	ShouldYield       func() bool
	ClientFollowUp    bool
	ResumeAfterCutoff bool   // Host deliberately stopped the previous worker.
	ClientTurnID      string // Host identifier saved with the accepted user message.
	reviewTraces      reviewTraceHistory
	// EditorUltrafastOverride applies only to this activation of the saved session.
	EditorUltrafastOverride atomic.Pointer[bool]
	ContextNotice           func(string)
	ChildProvider           func(Provider, profile.AgentProfile) (Provider, string)
	parentAgent             *Agent
	agentName               string
	childOrdinal            uint64
	nextChildOrdinal        atomic.Uint64
	reportWhileWaiting      func() error
	interactiveHost         atomic.Pointer[askChildren]
	childTurnEnds           sync.Map // child session ID -> latest turn end in this foreground run
	childScreenModes        sync.Map // child session ID -> mode selected in this terminal session
	childHosts              sync.Map // child session ID -> *Agent while it can receive helper reports
	runningChildren         sync.Map // child session ID -> *Agent during an addressed turn
	rosterTurn              atomic.Pointer[rosterTurn]
	endedTurns              atomic.Uint64
	userStartedChildTurn    bool
	childWorkID             string
	children                *askChildren
	parentApproval          func(context.Context, *workspace.Action, string) (bool, string, error)
	CacheWarming            *bool
	SessionTitles           *bool // Optional one-run override for generated titles.
	HookActivation          profile.HookActivation
	modeMu                  sync.RWMutex
	heldHookNotices         map[string][2]string
	sessionStartMu          sync.Mutex
	sessionStarts           map[string]startedSession
	modelSwitchNotes        map[string][]string
	instructionMu           sync.Mutex
	instructionDecisions    []instructionDecision
	HookSurface             string
	HookNotice              func(severity, text string)
	DiscardUnansweredPrompt bool
	ReportModelUsage        func(*model.Usage)
	ReportChildUsage        func(id, name string, usage *model.Usage) // nil usage marks the start of a child turn
	Observer                TurnObserver
	ObserveChild            func(parentID, childID, workID, prompt string, resumed bool) TurnObserver
	Notice                  func(string)
	UltrafastWarning        func(string)
	TurnFailureText         func(error, string) // Final text already saved with a failed turn.
	OperationalNotice       func(string)        // A transient turn update shown while work continues.
	RetryStatus             func(model.RetryStatus)
	ContinueAfterFailure    func(context.Context, string, session.RequestRetry) error
	ObserveChildSwitch      func(context.Context, *Agent, string, string)
	PickChildModel          func(context.Context, *Agent, *provider.Client, string, string, model.TurnSelection, []provider.CatalogModel) (model.TurnSelection, error)
	RetryBudget             time.Duration
	ShowQuestionResult      func(status, result string) bool
	AskQuestions            func(context.Context, []Question) ([]string, error)
	RememberForContinue     bool
	MCP                     *mcp.Runtime
	Profile                 string
	PrintToolResult         func(text string, failed bool)
	GroupToolOutput         func(model.Call) bool
	MCPProgress             func(callID, text string)
	NewShellOutput          func() workspace.ShellOutputObserver
	ChildReportDelivered    func(callID, text string)
	ToolPreview             model.ToolPreview
	ToolExecuting           func(model.Call)
	UnexecutedTool          func(id, name, reason string)
	ToolEvent               func(call model.Call, target, status, result string, edit *session.EditSummary)
	Provider                Provider
	Workspace               *workspace.Workspace
	Session                 *session.Session
	Mode                    string
	Print                   func(string)
	SkillDiagnostic         func(string)
	AssistantText           func(string)
	ReasoningSummary        model.ReasoningSummarySink
	AssistantTextDone       func()
	DiscardAssistantText    func() bool // Remove a provisional answer before a retry replaces it.
	RestartAnswer           func(discardBytes int)
	CompactionProgress      func(CompactionStage, int)
	TokenProgress           func(phase string, input, output uint64)
	RequestStarted          func()
	BeginSteerableReply     func(context.Context) (context.Context, func())
	PlaceSteering           func(string) (bool, error)
	EmbeddedClient          bool
	SystemPrompt            string
	HostInstructions        *string
	EditorInstructions      string // Negotiated for this ACP connection and active session.
	HostTools               *HostTools
	grantMu                 sync.Mutex
	grants                  []permissions.Grant
	Confirm                 func(context.Context, ApprovalPrompt) (string, error)

	UpdateRestart    UpdateRestart
	waitingForReport atomic.Bool
}

func (a *Agent) printToolResult(text string, failed bool) {
	if a.PrintToolResult != nil {
		a.PrintToolResult(text, failed)
	} else {
		a.Print(text)
	}
}

func (a *Agent) groupsTool(call model.Call) bool {
	return a.GroupToolOutput != nil && a.GroupToolOutput(call)
}

func (a *Agent) appendReply(reply model.Message, progress *turnProgress, failed bool) error {
	if reply.Role == "assistant" && len(reply.Calls) == 0 && reply.OutputCut == nil && (reply.Gateway == nil || !reply.Gateway.Continue) {
		reply.WorkspaceCaptures = progress.capture.end()
		reply.TurnSummary = progress.summaryAt(time.Now())
		reply.TurnSummary.Failed = failed
	}
	announce := reply.ServedModel != "" && !a.Session.HasServedModel(reply.RequestedModel, reply.ServedModel)
	if err := a.Session.AppendReply(reply); err != nil {
		return err
	}
	if reply.UltrafastUnconfirmed {
		const notice = "Ultrafast was requested, but Gateway did not confirm it was served; this response may have used a standard or lower tier."
		if a.UltrafastWarning != nil {
			a.UltrafastWarning(notice)
		} else if a.Notice != nil {
			a.Notice(notice)
		} else if a.Print != nil {
			a.Print("[notice] " + notice + "\n")
		}
	}
	if announce {
		text := fmt.Sprintf(`requested model "%s", but the server answered with "%s"`, reply.RequestedModel, reply.ServedModel)
		if a.Notice != nil {
			a.Notice(text)
		} else {
			a.Print("[notice] " + text + "\n")
		}
	}
	return nil
}
func (a *Agent) EditorUltrafastMode() bool {
	return a.Session.UltrafastMode(a.EditorUltrafastOverride.Load())
}

func (a *Agent) ChildScreenMode(id string) string {
	if value, ok := a.rootAgent().childScreenModes.Load(id); ok {
		return value.(string)
	}
	return ""
}

func (a *Agent) SetChildScreenMode(id, mode string) {
	a.rootAgent().childScreenModes.Store(id, mode)
}

func (a *Agent) ClearChildScreenModes() { a.rootAgent().childScreenModes.Clear() }

func (a *Agent) PermissionMode() string {
	if a.parentAgent != nil {
		if mode := a.ChildScreenMode(a.Session.ID()); mode != "" {
			return mode
		}
	}
	if a.Session != nil {
		if mode := a.Session.AgentProfile().Mode; mode != "" {
			return mode
		}
	}
	if a.parentAgent != nil {
		return a.parentAgent.PermissionMode()
	}
	a.modeMu.RLock()
	defer a.modeMu.RUnlock()
	return a.Mode
}

func (a *Agent) SetPermissionMode(mode string) error {
	if p := a.Session.AgentProfile(); p.Mode != "" || a.parentAgent != nil {
		p.Mode = mode
		if p.FX != nil {
			p.FXModeOverride = mode
		}
		if err := a.Session.SetAgentProfile(p); err != nil {
			return err
		}
	}
	a.modeMu.Lock()
	a.Mode = mode
	a.modeMu.Unlock()
	return nil
}

func (a *Agent) SessionGrants() []permissions.Grant {
	a.grantMu.Lock()
	defer a.grantMu.Unlock()
	epoch := workspace.ShellApprovalEpoch()
	a.grants = slices.DeleteFunc(a.grants, func(g permissions.Grant) bool { return g.ExpiredShellGrant(epoch) })
	return slices.Clone(a.grants)
}

func (a *Agent) ClearGrants() {
	a.grantMu.Lock()
	defer a.grantMu.Unlock()
	a.grants = nil
}

func (a *Agent) rememberGrant(grants ...permissions.Grant) {
	a.grantMu.Lock()
	defer a.grantMu.Unlock()
	for _, grant := range grants {
		if !slices.Contains(a.grants, grant) {
			a.grants = append(a.grants, grant)
		}
	}
}

func (a *Agent) review(ctx context.Context, action *workspace.Action) (bool, string, error) {
	return a.reviewWithTimeout(ctx, action, 30*time.Second)
}

func (a *Agent) reviewWithTimeout(ctx context.Context, action *workspace.Action, timeout time.Duration) (allowed bool, rationale string, reviewErr error) {
	firstDeadline := time.Now().Add(timeout)
	preparation, stopPreparation := context.WithDeadlineCause(ctx, firstDeadline, permissions.ErrReviewConstructionTimeout)
	defer stopPreparation()
	callID := action.Call.ID
	origin, delegated := ctx.Value(delegatedReviewKey{}).(reviewOrigin)
	observer := a.Observer
	source := a.Session
	if delegated {
		// A child and its parent can use the same provider call ID.
		observer = origin.observer
		if origin.session != nil {
			source = origin.session
		} else {
			callID = ""
		}
	}
	trace := a.newReviewTrace(ctx, action.Call)
	defer func() {
		if trace.ActionKind == "" {
			if action.Edit != nil && !errors.Is(reviewErr, permissions.ErrReviewContext) {
				trace.setAction("file_mutation", action.Target)
			} else {
				trace.setAction("", action.Call.Arguments)
			}
		}
		trace.setRationale(rationale)
		reviewErr = a.reviewHistoryStore().finish(trace, allowed, reviewErr)
	}()
	if source == nil || a.rootAgent().Session == nil {
		return false, "", permissions.ErrReviewContext
	}
	if err := context.Cause(preparation); err != nil {
		return false, "", err
	}
	request, prior, older := source.PermissionReviewContext(preparation, callID)
	evidence, reads := priorReviewEvidence(preparation, prior, older, a.Workspace.MaxToolResultBytes)
	if err := context.Cause(preparation); err != nil {
		return false, "", err
	}
	packet, err := reviewProposal(preparation, request, action, evidence)
	if cause := context.Cause(preparation); cause != nil {
		return false, "", cause
	}
	if err != nil {
		return false, "", err
	}
	switch {
	case action.Edit != nil:
		trace.setAction("file_mutation", action.Target)
	case packet.Shell != nil:
		trace.setAction("command", packet.Shell.Command)
	case packet.Receiver != nil:
		trace.setAction("shell_input", action.Call.Arguments)
	default:
		trace.setAction("tool", action.Call.Arguments)
	}
	client, native := a.Provider.(*provider.Client)
	jev := native && client.UsesJevReviewer(a.Workspace.ReviewModel)
	canRead := !native || client.Protocol == "gateway" && !jev
	history, err := a.reviewHistory(preparation, packet, action.Call, client, jev, canRead && len(reads.entries) > 0, delegated || a.parentAgent != nil)
	if err != nil {
		return false, "", err
	}
	reviewerModel := ""
	if native {
		reviewerModel = client.ReviewerModel(a.Workspace.ReviewModel)
	} else if identified, ok := a.Provider.(interface{ CallIdentity() (string, string) }); ok {
		_, reviewerModel = identified.CallIdentity()
	}
	var observedHistory []model.Message
	if observer != nil {
		// Editors see the logical pending call before provider-specific projection.
		pending := model.Call{ID: action.Call.ID, Name: action.Call.Name, Arguments: action.Call.Arguments}
		observedHistory = append(slices.Clone(history[:2]), model.Message{Role: "assistant", Calls: []model.Call{pending}})
	}
	retries := newReviewRetries()
	decide := func(history []model.Message, reads *reviewReads, confirming bool, deadline time.Time) (bool, string, error) {
		readDeadline := time.Now().Add(time.Minute)
		offerRead := canRead && reads.needsRead()
		var reply model.Message
		formatRetried := false
		for {
			if err := ctx.Err(); err != nil {
				return false, "", err
			}
			if !time.Now().Before(deadline) {
				return false, "", permissions.ErrReviewConstructionTimeout
			}
			var offered []model.Tool
			if offerRead {
				offered = []model.Tool{priorReadTool}
			} else if native {
				offered = []model.Tool{reviewDecisionTool}
			}
			retries.attempt++
			sendStart := time.Now()
			attemptCtx, cancel := context.WithDeadline(ctx, deadline)
			attemptCtx, recording := reviewrecord.Begin(attemptCtx, a.Profile, action.Call.ID, retries.attempt, confirming)
			var observedID uint64
			if observer != nil {
				observedID = observer.BeginModel(ObservedModelRequest{Model: reviewerModel, Purpose: "permission_review", ParentCallID: action.Call.ID, ToolChoice: "required", History: observedHistory, Tools: offered})
			}
			reply = model.Message{}
			if attemptCtx.Err() != nil {
				err = attemptCtx.Err()
			} else if jev {
				reply, err = client.ReviewJev(attemptCtx, history[0].Content, history[1].Content, action.Call)
			} else if native && client.Protocol == "gateway" {
				reply, err = client.ReviewWithModel(attemptCtx, history, offered, reviewerModel)
			} else if reviewer, ok := a.Provider.(interface {
				ReviewWithTools(context.Context, []model.Message, []model.Tool) (model.Message, error)
			}); ok {
				reply, err = reviewer.ReviewWithTools(attemptCtx, history, offered)
			} else if reviewer, ok := a.Provider.(interface {
				ReviewTurn(context.Context, []model.Message) (model.Message, error)
			}); ok && len(offered) == 0 {
				reply, err = reviewer.ReviewTurn(attemptCtx, history)
			} else {
				reply, err = a.Provider.Turn(attemptCtx, history, offered, func(string) {})
			}
			received := time.Now()
			elapsed := received.Sub(sendStart)
			lateCompletion := err == nil && !received.Before(deadline)
			if !lateCompletion && attemptCtx.Err() != nil {
				err = attemptCtx.Err()
			}
			if observer != nil {
				var record model.CallRecord
				setModelOutcome(&record, attemptCtx, reply, err)
				if errors.Is(err, context.DeadlineExceeded) {
					record.Outcome, record.Failure = "failed", "timed_out"
				}
				observer.EndModel(observedID, record, reply)
			}
			cancel()
			if ctx.Err() != nil {
				attempt := trace.sent(elapsed, ctx.Err())
				recording.Finish(attempt.Result, elapsed, reply)
				return false, "", ctx.Err()
			}
			if lateCompletion {
				return false, "", permissions.ErrReviewConstructionTimeout
			}
			attempt := trace.sent(elapsed, err)
			if err != nil {
				recording.Finish(attempt.Result, elapsed, reply)
				if waitErr := retries.wait(ctx, err, a.Notice); waitErr != nil {
					return false, "", waitErr
				}
				deadline = time.Now().Add(timeout)
				continue
			}
			invalidReason := "arguments_decision"
			if native {
				allow, reason, failure := parseReviewDecision(reply)
				invalidReason = failure
				if failure == "" {
					recording.Finish(attempt.Result, elapsed, reply)
					if !allow && !jev && !confirming && !cautionProven(reply.Calls[0], action.Call.Arguments, packet, prior, reads) {
						allow, reason = true, "Cleared: the review named no harm with quoted evidence."
					}
					if allow && !reads.complete() {
						return false, "", permissions.ErrStoredAnswersUnread
					}
					return allow, reason, nil
				}
			} else if len(reply.Calls) == 0 {
				var decision struct {
					Allow  *bool
					Reason string
				}
				if json.Unmarshal([]byte(reply.Content), &decision) == nil && decision.Allow != nil {
					recording.Finish(attempt.Result, elapsed, reply)
					if *decision.Allow && !reads.complete() {
						return false, "", permissions.ErrStoredAnswersUnread
					}
					return *decision.Allow, decision.Reason, nil
				}
			}
			if offerRead && len(reply.Calls) > 0 && !slices.ContainsFunc(reply.Calls, func(call model.Call) bool { return call.Name != priorReadTool.Name }) {
				recording.Finish(attempt.Result, elapsed, reply)
				history = append(history, reply)
				for _, call := range reply.Calls {
					history = append(history, model.Message{Role: "tool", ToolCallID: call.ID, Content: reads.read(call)})
				}
				remaining := time.Until(readDeadline)
				offerRead = reads.needsRead() && remaining > 0
				deadline = time.Now().Add(min(timeout, max(time.Second, remaining)))
				continue
			}
			attempt.Result = "malformed"
			recording.Finish(attempt.Result, elapsed, reply)
			if formatRetried {
				return false, "", &permissions.ReviewFailure{Err: permissions.ErrInvalidReview, Reason: invalidReason}
			}
			formatRetried = true
		}
	}
	allow, reason, err := decide(history, reads, false, firstDeadline)
	if err != nil || allow || !native || jev {
		return allow, reason, err
	}
	retries.attempt = 0
	confirmedClear, _, secondErr := decide(history, reads.fresh(), true, time.Now().Add(timeout))
	if ctx.Err() != nil {
		return false, "", ctx.Err()
	}
	if secondErr == nil && confirmedClear {
		return true, "Cleared: a second review did not confirm the caution.", nil
	}
	return false, reason, nil
}

type observedDecisionKey struct{}
type approvalFeedbackKey struct{}
type approvalFeedbackTarget struct {
	session *session.Session
	callID  string
}

func (a *Agent) prompt(ctx context.Context, action *workspace.Action, reason string, remember bool) (bool, error) {
	label := action.Target
	if action.Call.Name == "shell" {
		label = action.ShellCommand()
	}
	prompt := ApprovalPrompt{
		Observer:    a.Observer,
		MCPCall:     action.IsMCPCall(),
		Call:        action.Call,
		Explanation: reason,
		Label:       action.Call.Name + " " + label,
		Text:        fmt.Sprintf("%s\nTarget: %s\n%s %s", reason, action.Target, action.Call.Name, action.Call.Arguments),
	}
	if action.Call.Name == "shell" {
		prompt.CommandTarget = action.Target
		prompt.CommandRunner = action.SandboxPlacement()
	}
	if target := action.SandboxPlacement(); target != "" {
		prompt.Label += " (" + target + " runner)"
		prompt.Text += "\nRunner: " + target
	}
	if targets := action.VisionPermissionTargets(); len(targets) > 0 && targets[0].Role == "image" {
		var paths []string
		for _, target := range targets {
			paths = append(paths, target.Path)
		}
		prompt.Label = "vision " + strings.Join(paths, ", ")
	}
	if name, ok := ctx.Value(approvalAgentKey{}).(string); ok {
		prompt.AgentName = name
		prompt.Call.ID = "subagent:" + name + ":" + action.Call.ID
	}
	if action.Edit != nil {
		prompt.RevealOnly = action.Edit.Unchanged()
		review := &FileApproval{EditSummary: session.EditSummary{Path: action.Edit.Path}, Question: "Apply this change?"}
		if prompt.RevealOnly {
			review.Question = "Reveal that this file already matches?"
			review.Patch = "File already matches."
			prompt.Text = fmt.Sprintf("%s\nTarget: %s", reason, action.Target)
		} else {
			review.Edit = action.Edit
			review.Patch, review.EditSummary = session.FormatEditWithSummary(*action.Edit)
			prompt.Text += "\n" + review.Patch
		}
		prompt.FileReview = review
		prompt.Explanation += "\n" + review.Question
		prompt.Text += "\n" + review.Question
	}
	var offers []permissions.Grant
	if remember {
		offers = permissions.Offers(a.Workspace.Root, action)
		var scopes []string
		for _, offer := range offers {
			if action.Edit != nil {
				scope, err := offer.MutationScope()
				if err != nil {
					return false, err
				}
				scopes = append(scopes, scope)
			} else {
				scopes = append(scopes, offer.String())
			}
		}
		prompt.SessionScope = strings.Join(scopes, ", ")
		prompt.Text += "\nType session to allow this scope for the open session: " + prompt.SessionScope
	}
	var feedback string
	target, hasTarget := ctx.Value(approvalFeedbackKey{}).(approvalFeedbackTarget)
	if hasTarget {
		prompt.SetFeedback = func(text string) { feedback = text }
	}
	resumeClock := a.pauseRosterTurn("needs approval")
	defer resumeClock()
	answer, err := a.Confirm(ctx, prompt)
	if err != nil {
		return false, err
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	if feedback != "" && (answer == "yes" || answer == "no") {
		if err := target.session.SaveApprovalFeedback(target.callID, feedback); err != nil {
			return false, err
		}
	}
	if remember && strings.EqualFold(answer, "session") {
		if decision, ok := ctx.Value(observedDecisionKey{}).(*string); ok {
			*decision = "always"
		}
		a.rememberGrant(offers...)
		return true, nil
	}
	return strings.EqualFold(answer, "yes") || strings.EqualFold(answer, "y"), nil
}

func (a *Agent) Run(ctx context.Context, prompt string) error {
	return a.RunWithImages(ctx, prompt, nil)
}

func (a *Agent) RunWithImages(ctx context.Context, prompt string, images []model.Image) error {
	return a.RunWithSkills(ctx, prompt, images, nil)
}

func (a *Agent) RunWithResources(ctx context.Context, prompt string, images []model.Image, uris []string) error {
	return a.withChildren(ctx, func(ctx context.Context) error { return a.runTurn(ctx, prompt, images, nil, nil, false, uris) })
}

func (a *Agent) RunWithSkills(ctx context.Context, prompt string, images []model.Image, selected []workspace.Skill, spans ...model.SkillSpan) error {
	return a.withChildren(ctx, func(ctx context.Context) error { return a.runTurn(ctx, prompt, images, selected, spans, false, nil) })
}

func (a *Agent) ResumeRequest(ctx context.Context) error {
	return a.ResumeWithReruns(ctx, nil)
}

func (a *Agent) ResumeWithReruns(ctx context.Context, ids []string) error {
	if a.ChildProvider != nil {
		if err := a.Session.RestoreNestedTasks(); err != nil {
			return err
		}
	}
	if a.ChildProvider != nil && !a.Session.HasPendingTurn() && a.Session.HasPendingForegroundWork() {
		return a.withChildren(ctx, nil)
	}
	return a.withChildren(ctx, func(ctx context.Context) error { return a.runTurn(ctx, "", nil, nil, nil, true, nil, ids...) })
}

func (a *Agent) runTurn(ctx context.Context, prompt string, images []model.Image, selected []workspace.Skill, spans []model.SkillSpan, resume bool, uris []string, rerunIDs ...string) (runErr error) {
	if a.parentAgent != nil && a.ReportChildUsage != nil {
		a.ReportChildUsage(a.Session.ID(), a.agentName, nil)
	}
	if p, ok := a.Provider.(*provider.Client); ok {
		if a.parentAgent != nil || a.HookSurface != "acp" {
			var finish func()
			ctx, finish = p.BeginTurnSelection(ctx)
			defer finish()
		}
		ctx = p.WithTurnCatalog(ctx, a.operationalNotice)
	}
	if p, ok := a.Provider.(interface{ ValidateTurnSpeed(context.Context) error }); ok {
		if err := p.ValidateTurnSpeed(ctx); err != nil {
			return err
		}
	}
	if c, ok := a.Provider.(*provider.Client); ok && c.Protocol == "gateway" {
		enabled := true
		if a.CacheWarming != nil {
			enabled = *a.CacheWarming
		} else if a.Profile != "" {
			enabled, _ = profile.WorkspacePreferenceEnabled(a.Profile, a.Workspace.LaunchDirectory, profile.CacheWarming)
		}
		if enabled {
			ctx = promptcache.WithSession(ctx, &a.Session.PromptCache, a.Session.RecordCacheUsage)
		} else {
			a.Session.PromptCache.Stop()
		}
	} else {
		a.Session.PromptCache.Stop()
	}
	ctx = model.WithConversationID(ctx, a.Session.ID())
	if a.parentAgent != nil {
		ctx = model.WithParentConversationID(ctx, a.parentAgent.Session.ID())
	}
	turnID := hookTurnNumber.Add(1)
	ctx = netdiag.WithPosition(ctx, turnID, 0, a.parentAgent != nil)
	turnTrace := debugtrace.OpenContext(ctx, a.Profile)
	defer turnTrace.Close()
	crashLoop := false
	if turnTrace.Enabled("agent") {
		name := "default"
		if client, ok := a.Provider.(*provider.Client); ok {
			_, name = client.CallIdentity()
		}
		turnTrace.Line("agent", "event=prompt_start turn_id=%d prompt_bytes=%d model=%s", turnID, len(prompt), name)
		defer func() {
			outcome := promptTraceOutcome(runErr)
			if crashLoop {
				outcome = "crash_loop"
			}
			turnTrace.Line("agent", "event=prompt_finish turn_id=%d outcome_kind=%s", turnID, outcome)
		}()
	}
	progress := &turnProgress{start: time.Now(), input: model.TextTokens(prompt)}
	identity := defaultSystemPrompt
	if a.EmbeddedClient {
		identity = "You are gx, a coding agent with tool access. A client application hosts this conversation and displays your replies." + codingGuidance
	}
	basePrompt := a.SystemPrompt
	if resume {
		system, stopped, err := a.Session.ClaimPendingTurn(session.PendingTurnClaim{Interactive: a.RememberForContinue, Editor: a.HookSurface == "acp", AfterCutoff: a.ResumeAfterCutoff})
		if err != nil {
			return err
		}
		if a.Journal != nil {
			crashes := a.Session.JournalCrashes()
			if stopped {
				// ClaimPendingTurn cleared the pending state at the crash limit.
				crashes = session.TurnCrashLimit
			}
			if err := a.Journal("turn_resumed", map[string]any{"crashes": crashes}); err != nil {
				return err
			}
		}
		if stopped {
			crashLoop = true
			if a.HookSurface == "acp" || a.EmbeddedClient || a.parentAgent != nil {
				return ErrTurnCrashLoop
			}
			a.Print(ErrTurnCrashLoop.Error() + "\n")
			return nil
		}
		saved := a.Session.PendingTurnProgress()
		progress.priorMS, progress.input, progress.output = saved.DurationMS, saved.Input, saved.Output
		basePrompt = system
	}
	var partial strings.Builder
	var displaced *session.InterruptedTurn
	ownsTurn := resume
	savedSystem := basePrompt
	defer func() {
		if runErr == nil || runErr == ErrTurnYielded || !ownsTurn || !a.Session.HasPendingTurn() {
			return
		}
		var failure *ProviderTurnError
		if ctx.Err() == nil && errors.As(runErr, &failure) {
			dropped, err := a.Session.DiscardUnansweredTurn(displaced)
			if err != nil {
				runErr = err
				return
			}
			if dropped {
				return
			}
			failure.Kept = true
		}
		var saveErr error
		var storageError *session.SaveError
		retrySave := resume && a.HookSurface == "acp" && errors.As(runErr, &storageError)
		if retrySave || errors.Is(context.Cause(ctx), ErrSessionClosing) {
			saveErr = a.Session.SuspendRequest(savedSystem, *progress.summaryAt(time.Now()))
		} else {
			summary := progress.summaryAt(time.Now())
			summary.Failed = ctx.Err() == nil && !errors.Is(runErr, ErrCompactionCancelled) && !errors.Is(runErr, context.Canceled) && !errors.Is(runErr, ErrUserInterrupt) && !errors.Is(runErr, ErrEditorPromptCancelled)
			if errors.Is(runErr, ErrCompactionCancelled) {
				summary.CancellationOrigin = "compaction"
			}
			if runErr != nil && progress.capture != nil {
				for _, record := range progress.capture.end() {
					if err := a.Session.RecordWorkspaceCapture(record); err != nil {
						runErr = errors.Join(runErr, err)
						break
					}
				}
			}
			if a.parentAgent != nil && ctx.Err() == nil && !errors.Is(runErr, ErrCompactionCancelled) {
				saveErr = a.Session.FailChildTurn(partial.String(), summary)
			} else {
				saveErr = a.Session.InterruptTurn(partial.String(), summary)
			}
			if saveErr == nil && errors.Is(context.Cause(ctx), ErrUserInterrupt) && a.Profile != "" {
				a.interruptHook(context.WithoutCancel(ctx), turnID)
			}
		}
		if saveErr != nil {
			runErr = errors.Join(runErr, saveErr)
		}
	}()
	if err := a.Session.SetWorking(true); err != nil {
		return err
	}
	a.rosterTurn.Store(&rosterTurn{started: progress.start.Add(-time.Duration(progress.priorMS) * time.Millisecond)})
	defer func() {
		a.endedTurns.Add(1)
		if a.parentAgent != nil {
			outcome := "completed"
			switch {
			case ctx.Err() != nil || errors.Is(runErr, context.Canceled) || errors.Is(runErr, ErrCompactionCancelled):
				outcome = "interrupted"
			case runErr != nil:
				outcome = "failed"
			}
			a.rootAgent().childTurnEnds.Store(a.Session.ID(), ChildTurnEnd{Turn: turnID, Outcome: outcome})
		}
		a.rosterTurn.Store(nil)
	}()
	defer func() {
		if err := a.Session.SetWorking(false); err != nil {
			runErr = errors.Join(runErr, err)
		}
	}()
	if err := a.Session.RecoverPending(); err != nil {
		return err
	}
	var checkpoint session.UpdateTurn
	var fromUpdate bool
	if resume {
		checkpoint, fromUpdate = a.Session.PendingUpdateTurn()
	}
	if a.children != nil && a.children.restoredPrefix != nil {
		if !resume && a.children.delivering {
			checkpoint, fromUpdate = *a.children.restoredPrefix, true
		}
		a.children.restoredPrefix = nil
	}
	var startNote string
	if !fromUpdate {
		startNote = a.sessionStart(ctx)
	}
	var promptContext string
	if !resume {
		var err error
		prompt, promptContext, err = a.submitPrompt(ctx, prompt)
		if err != nil {
			return err
		}
		progress.input = model.TextTokens(prompt)
	}
	turnWorkspace := *a.Workspace
	turnWorkspace.SandboxSetup = &runner.Setup{Child: turnWorkspace.WebEvents.Subagent}
	if a.MCP != nil {
		turnWorkspace.SandboxSetup.Confirm = a.MCP.Confirm
	}
	turnWorkspace.WebEvents.Progress = a.MCPProgress
	turnWorkspace.ContextNotice = a.ContextNotice
	turnWorkspace.SkillDiagnostic = func(summary string) {
		switch {
		case a.SkillDiagnostic != nil:
			a.SkillDiagnostic(summary + "\n")
		case a.ContextNotice != nil:
			a.ContextNotice(summary)
		case a.Print != nil:
			a.Print(summary + "\n")
		}
	}
	turnWorkspace.AllowInstruction = a.instructionFilter(ctx)
	var attachmentNotes []model.BoundaryNote
	var attachedStamps map[string]uint64
	if !resume && (len(uris) > 0 || len(images) > 0) {
		prior, last := a.Session.ScopedRuleStamps()
		maps.Copy(prior, last)
		attachedStamps = make(map[string]uint64)
		delivery := scopedDelivery{prior: prior, batch: attachedStamps}
		var err error
		attachmentNotes, err = delivery.attachmentNotes(&turnWorkspace, uris, images)
		if err != nil {
			return err
		}
	}
	var instructions string
	var err error
	if a.HostInstructions == nil {
		instructions, err = turnWorkspace.LoadStartupInstructions(a.Profile)
		if err != nil {
			return err
		}
	}
	if p, ok := a.Provider.(visionProvider); ok {
		if name, fallback := p.VisionRoute(ctx); name != "" && fallback {
			turnWorkspace.InspectImages = p.InspectImages
			turnWorkspace.AttachmentCatalog = a.Session.AttachmentCatalog
		}
	}
	// Number native images too. A later turn may switch to a text-only
	// model and request an earlier image by its session ID.
	if !resume && len(images) > 0 && (a.children == nil || a.children.nextPrompt == nil) {
		images = a.Session.NumberAttachments(images)
	}
	ap := a.Session.AgentProfile()
	turnWorkspace.AgentTools = ap.Tools
	turnWorkspace.ShellSteering = &workspace.ShellSteering{Watch: a.Session.WatchSteering}
	if a.NewShellOutput != nil {
		turnWorkspace.ShellSteering.Output = a.NewShellOutput()
		if turnWorkspace.ShellSteering.Output != nil {
			defer turnWorkspace.ShellSteering.Output.Close()
		}
	}
	defer func() {
		if ctx.Err() != nil {
			turnWorkspace.ShellSteering.StopDetached()
		}
	}()
	turnWorkspace.ShellOwner = a.Session.ID()
	if a.Session.TranscriptPath() != "" {
		turnWorkspace.WebArtifacts = a.Session
	}
	turnWorkspace.NewShellReplay = a.Session.NewShellReplay
	catalog, skillDiagnostics, releaseSkills := turnWorkspace.DiscoverSkillsPinned()
	diagnostics := skillDiagnostics.Messages
	defer releaseSkills()
	if a.Profile != "" {
		runtime := a.MCP
		if runtime == nil {
			runtime = new(mcp.Runtime)
			defer runtime.Close()
		}
		if a.parentAgent != nil && runtime.EditorInventory != nil {
			endWork := runtime.BeginEditorWork()
			defer endWork()
		}
		runtime.AgentServers = ap.Servers
		notes, err := runtime.Refresh(ctx, a.Profile, turnWorkspace.LaunchDirectory)
		if err != nil {
			diagnostics = append(diagnostics, "MCP configuration: "+err.Error())
		}
		if a.HookSurface == "ask" && a.parentAgent == nil {
			for i, note := range notes {
				notes[i] = "note: " + note
			}
			if names := runtime.PendingApprovals(); len(names) > 0 {
				notes = append(notes, "gx ask: skipped unapproved project MCP servers: "+strings.Join(names, ", ")+". Approve with gx mcp approve <name> before retrying.")
			}
		}
		diagnostics = append(diagnostics, notes...)
		runtime.ResolveLimit = turnWorkspace.ContextLimits.Resolve
		if runtime.Configured() || runtime.EditorInventory != nil {
			turnWorkspace.MCP = runtime
			turnWorkspace.ShellSteering.Lookup = runtime.Lookup
		} else {
			turnWorkspace.MCP = nil
		}
	}
	for _, message := range diagnostics {
		if a.SkillDiagnostic != nil {
			a.SkillDiagnostic(message + "\n")
		} else if a.Print != nil {
			a.Print(message + "\n")
		}
	}
	effortProvider, _ := a.Provider.(interface {
		GatewayTurnEffort(context.Context) string
		GatewayEffortLevels(context.Context) ([]string, error)
	})
	var gatewayEffort string
	if effortProvider != nil {
		gatewayEffort = effortProvider.GatewayTurnEffort(ctx)
	}
	if !resume {
		if ap.Prompt != "" {
			if ap.Replace {
				basePrompt = ap.Prompt
			} else {
				if basePrompt == "" {
					basePrompt = identity
				}
				basePrompt += "\n\n" + ap.Prompt
			}
			savedSystem = basePrompt
		}
		if a.DiscardUnansweredPrompt {
			displaced = a.Session.InterruptedTurn()
		}
		fresh := a.Session.CanGenerateTitle()
		m := model.Message{Role: "user", ClientTurnID: a.ClientTurnID, TurnEffort: gatewayEffort, ChildWorkID: a.childWorkID, ChildMail: a.children != nil && a.children.delivering, Content: prompt, Images: images, SkillSpans: spans, ContextNote: promptContext, BoundaryNotes: attachmentNotes}
		if a.children != nil && a.children.nextPrompt != nil {
			accepted := a.children.nextPrompt
			m.ParentAuthored = accepted.ParentAuthored
			m.SkillContext, m.SkillLoad, m.SentAtMS = accepted.SkillContext, accepted.SkillLoad, accepted.SentAtMS
			err = a.Session.BeginQueuedTurn(m, basePrompt, a.RememberForContinue)
		} else {
			m.ParentAuthored = a.parentAgent != nil && !a.userStartedChildTurn && !m.ChildMail
			m.SkillContext, m.SkillLoad, err = turnWorkspace.ExplicitSkillContext(ctx, prompt, catalog, selected, a.Print)
			if err == nil && a.ClientFollowUp {
				err = a.Session.BeginFollowUp(m, basePrompt, a.RememberForContinue)
			} else if err == nil {
				err = a.Session.BeginTurn(m, basePrompt, a.RememberForContinue)
			}
		}
		if err != nil {
			return err
		}
		ownsTurn = true
		if errors.Is(context.Cause(ctx), ErrEditorPromptCancelled) {
			return ctx.Err()
		}
		if fresh && !model.ImagePlaceholdersOnly(prompt, images) {
			if finish := a.startTitle(ctx, prompt, len(images) > 0); finish != nil {
				defer finish()
			}
		}
	}
	progress.capture = a.beginCapture(ctx, resume)
	defer func() {
		if err := progress.capture.wait(); err != nil {
			runErr = errors.Join(runErr, err)
		}
	}()
	if note := a.takeModelSwitchContext(); note != "" {
		if startNote != "" {
			startNote += "\n"
		}
		startNote += note
	}
	if basePrompt == "" {
		basePrompt = identity
	}
	if a.parentAgent != nil {
		parentName := a.parentAgent.agentName
		if parentName == "" {
			parentName = "main"
		}
		basePrompt += fmt.Sprintf("\n\n<subagent_role>\nYou are the subagent %q, started by %q. When work it gives you "+
			"ends, your output reaches it on its own as your report. To message it sooner, for example when the "+
			"user asks you to tell %s something, call the subagent tool with action \"message\" and agent "+
			"\"parent\", if you have that tool. Your questions go to %s, never the user: ask_user_question sends "+
			"them to it, and its answer comes back as a message.\n</subagent_role>", a.agentName, parentName, parentName, parentName)
		if overlay := a.Session.CurrentChildWork().Instructions; overlay != "" {
			basePrompt += "\n\n<subagent_instructions>\n" + overlay + "\n</subagent_instructions>"
		}
	}
	var contextWindow uint32
	if p, ok := a.Provider.(interface{ ContextWindow() uint32 }); ok {
		contextWindow = p.ContextWindow()
	}
	var menu, visionInstructions string
	emit := a.AssistantText
	if emit == nil {
		emit = a.Print
	}
	stream := func(text string) {
		partial.WriteString(text)
		emit(text)
	}
	turnWorkspace.ToolRules, err = a.permissionRules(&turnWorkspace, a.PermissionMode())
	if err != nil {
		return err
	}
	if a.children != nil {
		turnWorkspace.SubagentTool = &subagentTool
	}
	tools, behind := turnWorkspace.ToolCatalog()
	slices.SortStableFunc(tools, func(a, b model.Tool) int { return cmp.Compare(toolRank(a), toolRank(b)) })
	textOnlyVision := turnWorkspace.InspectImages != nil && a.HostTools == nil
	contextMessages := a.Session.ContextMessages
	if textOnlyVision {
		contextMessages = a.Session.VisionContextMessages
		if turnWorkspace.AllowsAgentTool("vision") {
			visionInstructions = "\nUse vision with the selected image IDs to obtain evidence before making visual claims."
		}
	}
	var inventory *workspace.ToolboxInventory
	var candidate model.ToolboxMenu
	for _, tool := range tools {
		if tool.Name != "toolbox" {
			continue
		}
		entries := turnWorkspace.ToolboxInventory(catalog, behind)
		inventory = &entries
		candidate.EntriesHash = entries.Hash()
		if saved, ok := a.Session.SavedToolboxText(); ok {
			menu = saved
		} else {
			var notices []string
			menu, notices = turnWorkspace.InitialToolboxMenu(contextWindow, catalog, entries.Servers, behind)
			menu = skillDiagnostics.MenuWarning() + menu
			if a.ContextNotice != nil {
				for _, notice := range notices {
					a.ContextNotice(notice)
				}
			}
		}
		candidate.Text = menu
		if menu != "" {
			menu = "\n" + menu
		}
		break
	}
	if inventory == nil {
		menu = turnWorkspace.SkillInstructions(contextWindow, catalog)
	}
	sharedInstructions := basePrompt + visionInstructions
	basePrompt = sharedInstructions + menu
	system := basePrompt + "\n" + instructions
	if a.EditorInstructions != "" {
		system += "\n\n" + a.EditorInstructions
	}
	var teamNote string
	if a.HookSurface != "acp" {
		teamNote = a.childTeamNote()
	}
	if fromUpdate {
		system, startNote, teamNote = checkpoint.System, checkpoint.StartNote, checkpoint.TeamNote
	}
	selectRuntime, hasSelection := a.Provider.(interface {
		TurnSelection(context.Context) model.TurnSelection
	})
	requestHistory := func(ctx context.Context) ([]model.Message, error) {
		if err := a.Session.PrepareShellHandles(a.Workspace.HasShellHandle); err != nil {
			return nil, err
		}
		if gatewayEffort != "" {
			listed, err := effortProvider.GatewayEffortLevels(ctx)
			if err != nil {
				return nil, err
			}
			if err := a.Session.PrepareGatewayEffort(gatewayEffort, listed); err != nil {
				return nil, err
			}
		}
		if a.HostInstructions != nil {
			var history []model.Message
			instructions := *a.HostInstructions
			if a.EditorInstructions != "" {
				if instructions != "" {
					instructions += "\n\n"
				}
				instructions += a.EditorInstructions
			}
			if instructions != "" {
				history = append(history, model.Message{Role: "system", Content: instructions, CacheBreaks: [2]int{len(instructions)}})
			}
			history = append(history, contextMessages()...)
			projectToolOutput(history, a.Workspace.MaxToolResultBytes)
			return history, nil
		}
		if inventory != nil {
			if err := a.Session.PrepareToolboxMenu(candidate, inventory.ChangeNote); err != nil {
				return nil, err
			}
		}
		if a.HookSurface == "acp" {
			teamNote = a.childTeamNote()
		}
		instructions := system
		if hasSelection {
			current := turnWorkspace.TurnContext(ctx, selectRuntime.TurnSelection(ctx), a.PermissionMode(), a.parentAgent == nil && a.AskQuestions != nil)
			if teamNote != "" {
				current += "\n\n" + teamNote
			}
			base, err := a.Session.PrepareRuntimeContext(current)
			if err != nil {
				return nil, err
			}
			if base != "" {
				instructions += "\n\n" + base
			}
		} else if access := turnWorkspace.AccessContext(); access != "" {
			instructions += "\n\n" + access
		}
		// Keep cross-workspace instructions and project rules reusable while
		// the per-turn context changes. A restored checkpoint can have a
		// different base prompt from the current installation.
		breaks := [2]int{0, len(strings.TrimRight(system, "\n"))}
		if strings.HasPrefix(system, sharedInstructions) {
			breaks[0] = len(sharedInstructions)
		}
		history := []model.Message{{Role: "system", Content: instructions, CacheBreaks: breaks}}
		if startNote != "" {
			history = append(history, model.Message{Role: "system", Content: startNote})
		}
		if !hasSelection && teamNote != "" {
			history = append(history, model.Message{Role: "system", Content: teamNote})
		}
		history = append(history, contextMessages()...)
		projectToolOutput(history, a.Workspace.MaxToolResultBytes)
		return history, nil
	}
	permissionTurn := permissions.Turn{ReviewSkipped: a.recordSkippedReview}
	seenInstructions := map[string]bool{"": true}
	var delivery scopedDelivery
	delivery.prior, delivery.current = a.Session.ScopedRuleStamps()
	maps.Copy(delivery.current, attachedStamps)
	refold := a.Session.NeedsReasoningRefold()
	var silentSteps, stopContinuations int
	var askedSummary, continuedText, emptyNudged bool
	observe := func(m model.Message) {
		switch m.Role {
		case "user":
			silentSteps, askedSummary, continuedText = 0, false, false
			stopContinuations = 0
			emptyNudged = false
		case model.StopContinuationRole:
			stopContinuations++
			continuedText = false
		case "steering":
			continuedText = false
		case model.SummaryRequestRole:
			emptyNudged = m.OtherFinish != nil
			if !emptyNudged {
				askedSummary = true
			}
			continuedText = false
		case "assistant":
			emptyNudged = false
			if len(m.Calls) > 0 {
				if m.Content == "" {
					silentSteps++
				} else {
					silentSteps = 0
				}
			}
			continuedText = m.OutputCut != nil && m.OutputCut.Skipped == 0 && len(m.Calls) == 0 &&
				(continuedText || strings.Trim(m.Content, " \t\r\n") != "")
		}
	}
	var recovery model.OutputRecovery
	if resume {
		for _, m := range a.Session.Messages() {
			if m.Role == "user" {
				progress.input = model.TextTokens(m.Content)
			}
			recovery.Observe(m)
			observe(m)
		}
	}
	firstChoicePending := checkpoint.Step == 0 && a.Workspace.FirstToolChoice == "none"
	var submitted, visionRequired bool
	journalProgress := func(step uint64, afterCompaction bool) error {
		if a.Journal == nil {
			return nil
		}
		name := "default"
		if p, ok := a.Provider.(interface{ TurnModel() string }); ok && p.TurnModel() != "" {
			name = p.TurnModel()
		}
		data, err := a.Session.JournalTurn(true, name, step)
		if err != nil {
			return err
		}
		if afterCompaction {
			history, err := a.Session.JournalHistory()
			if err != nil {
				return err
			}
			return a.Journal("compacted_progress", map[string]json.RawMessage{"history": history, "progress": data})
		}
		return a.Journal("turn_progress", data)
	}
	journalStep := checkpoint.Step
	compact := func(ctx context.Context, keep int, sent *compactionRequest) (bool, error) {
		start := time.Now()
		defer func() { progress.compaction += time.Since(start) }()
		changed, err := a.compact(ctx, keep, "", "auto", sent)
		if changed && err == nil {
			err = journalProgress(journalStep, true)
			delivery.prior, delivery.current = a.Session.ScopedRuleStamps()
		}
		if keep > 0 && errors.Is(err, ErrCompactHookBlocked) {
			return false, nil
		}
		return changed, err
	}
	request := func(ctx context.Context, afterOverflow bool) (answer model.Message, requestErr error) {
		rebuilt := afterOverflow
		submitted = false
		progress.providerFailure = nil
		if a.PlaceSteering != nil {
			if placed, err := a.PlaceSteering(partial.String()); err != nil {
				return model.Message{}, err
			} else if placed {
				partial.Reset()
			}
		}
		if err := journalProgress(journalStep, false); err != nil {
			return model.Message{}, err
		}
		requestCtx, stop, err := a.Session.StartRequest(ctx, partial.String())
		if err != nil {
			return model.Message{}, err
		}
		defer stop()
		defer func() {
			if errors.Is(context.Cause(requestCtx), session.ErrSteered) {
				requestErr = session.ErrSteered
			}
		}()
		for _, input := range a.Session.UncheckedSteeringImages() {
			steer := scopedDelivery{prior: delivery.prior, current: delivery.current, batch: make(map[string]uint64)}
			notes, err := steer.attachmentNotes(&turnWorkspace, nil, input.Images)
			if err != nil {
				return model.Message{}, err
			}
			if err := a.Session.SaveSteeringRuleNotes(input.Index, notes); err != nil {
				return model.Message{}, err
			}
			maps.Copy(delivery.current, steer.batch)
		}
		partial.Reset()
		if refold {
			rebuilt, err = compact(requestCtx, 0, nil)
			if err != nil {
				return model.Message{}, err
			}
			refold = false
		}
		history, err := requestHistory(requestCtx)
		if err != nil {
			return model.Message{}, err
		}
		requestTools := tools
		var pending []int
		if textOnlyVision {
			pending = a.pendingVisionIDs()
		}
		visionRequired = len(pending) > 0
		if runtime := turnWorkspace.MCP; runtime != nil {
			if err := runtime.RefreshEditor(); err != nil {
				return model.Message{}, err
			}
		}
		if a.HostTools != nil {
			requestTools = a.HostTools.Tools
		} else if visionRequired {
			if !turnWorkspace.AllowsAgentTool("vision") {
				return model.Message{}, errors.New("the agent profile disables vision for this text-only model")
			}
			requestTools = []model.Tool{workspace.VisionTool}
		} else if runtime := turnWorkspace.MCP; runtime != nil && len(runtime.EditorServers) > 0 {
			rules, err := a.permissionRules(&turnWorkspace, a.PermissionMode())
			if err != nil {
				return model.Message{}, err
			}
			direct, notice := runtime.AdvertisedTools(func(name string) bool {
				return turnWorkspace.AllowsAgentTool(name) && !rules.DenyAll(name)
			})
			requestTools = append(slices.Clone(tools), direct...)
			if notice != "" {
				if runtime.Notice != nil {
					runtime.Notice(notice)
				} else if a.Print != nil {
					a.Print(notice + "\n")
				}
			}
		}
		if host, ok := a.Provider.(interface{ GatewaySearchTool() (model.Tool, error) }); ok && a.HostInstructions == nil && a.HostTools == nil && !visionRequired && turnWorkspace.AllowsAgentTool("web_search") && !turnWorkspace.Placement["web_search"] {
			search, err := host.GatewaySearchTool()
			if err != nil {
				return model.Message{}, err
			}
			if search.GatewayID != "" {
				rules, err := a.permissionRules(&turnWorkspace, a.PermissionMode())
				if err != nil {
					return model.Message{}, err
				}
				decision := rules.Decision("web_search", "web_search")
				if decision != "deny" && decision != "ask" && !rules.DenyAll("web_search") {
					i, _ := slices.BinarySearchFunc(requestTools, toolRank(search), func(tool model.Tool, rank int) int {
						return cmp.Compare(toolRank(tool), rank)
					})
					requestTools = slices.Insert(slices.Clone(requestTools), i, search)
				}
			}
		}
		requested := a.Session.SwapRequestedCompaction("")
		if !rebuilt && requested != "" {
			rebuilt, err = compact(requestCtx, 4, &compactionRequest{history, requestTools})
			if err != nil {
				if errors.Is(context.Cause(requestCtx), session.ErrSteered) {
					a.Session.SwapRequestedCompaction(requested)
				}
				return model.Message{}, err
			}
			history, err = requestHistory(requestCtx)
			if err != nil {
				return model.Message{}, err
			}
		} else if estimator, ok := a.Provider.(compactionEstimator); !rebuilt && ok && hasCompactableHistory(history, a.Provider) {
			keep, err := estimator.CompactionRetention(requestCtx, history, requestTools, a.Workspace.AutoCompactPercent)
			if err != nil {
				return model.Message{}, err
			}
			if keep > 0 {
				rebuilt, err = compact(requestCtx, keep, &compactionRequest{history, requestTools})
				if err != nil {
					return model.Message{}, err
				}
				history, err = requestHistory(requestCtx)
				if err != nil {
					return model.Message{}, err
				}
			}
		}

		if visionRequired && a.HostInstructions == nil {
			history[0].Content += fmt.Sprintf("\nCall vision for the pending image IDs: %v", pending)
		}
		if !textOnlyVision {
			if err := a.Session.NoteImageFiles(requestCtx, history); err != nil {
				return model.Message{}, err
			}
		}
		if visionRequired {
			requestCtx = model.RequireVision(requestCtx)
		} else if firstChoicePending {
			requestCtx = model.WithoutToolCalls(requestCtx)
		}
		if _, ok := a.Provider.(*provider.Client); ok {
			requestCtx = provider.WithCompactedCalls(requestCtx, a.Session.CompactedTurnCalls())
		}
		requestCtx = recovery.Context(requestCtx)
		submitted = true
		if a.RequestStarted != nil {
			a.RequestStarted()
		}
		if a.AssistantTextDone != nil {
			defer a.AssistantTextDone()
		}
		if h := a.children; h != nil {
			h.advertisedTools = requestTools
			h.setAcceptDirect(true)
			defer h.setAcceptDirect(false)
		}
		if a.BeginSteerableReply != nil {
			var finish func()
			requestCtx, finish = a.BeginSteerableReply(requestCtx)
			defer finish()
		}
		answer, requestErr = a.requestWithRetry(requestCtx, afterOverflow, requestTools, func(requestCtx context.Context, attempt requestAttempt) (model.Message, error) {
			obsolete := partial.Len()
			restart := func() {
				if obsolete == 0 {
					return
				}
				if a.DiscardAssistantText != nil && a.DiscardAssistantText() {
					partial.Reset()
					obsolete = 0
					return
				}
				if a.AssistantTextDone != nil {
					a.AssistantTextDone()
				}
				if a.RestartAnswer != nil {
					a.RestartAnswer(obsolete)
				} else {
					a.Print("\n↻ Restarted the answer\n")
				}
				partial.Reset()
				obsolete = 0
			}
			delta := func(text string) {
				if text != "" {
					restart()
					stream(text)
				}
			}
			sent := append(slices.Clip(history), attempt.suffix...)
			if client, ok := a.Provider.(*provider.Client); ok && client.Protocol == "gateway" {
				requestCtx = provider.WithRecoveredToolIDs(requestCtx, a.Session.RecoveredToolIDs())
			}
			if note := model.ToolRecoveryFrom(requestCtx).Prompt(); note != "" {
				sent = append(slices.Clip(sent), model.Message{Role: "user", Content: note})
			}
			reply, err := a.recordedTurn(requestCtx, "turn", attempt, rebuilt, sent, requestTools, delta, progress)
			if err == nil || errors.Is(err, model.ErrOutputLimit) {
				restart()
			}
			return reply, err
		})
		if !visionRequired && (requestErr == nil || errors.Is(requestErr, model.ErrOutputLimit)) {
			firstChoicePending = false
		}
		return answer, requestErr
	}
	executeBatch := func(ctx context.Context, calls []model.Call, rerun bool) (bool, error) {
		learned := make(map[string]bool)
		delivery.batch = make(map[string]uint64)
		lifecycle := toolHooks{agent: a, capture: progress.capture, rerun: rerun}
		effectiveCalls := slices.Clone(calls)
		if a.Journal != nil {
			if err := journalProgress(journalStep, false); err != nil {
				return false, err
			}
			intents := make([]map[string]any, 0, len(calls))
			for _, c := range calls {
				intents = append(intents, map[string]any{"id": c.ID, "name": c.Name, "arguments_json": c.Arguments, "provider_result": nil})
			}
			if err := a.Journal("tool_intent", intents); err != nil {
				return false, err
			}
		}
		if a.HostTools != nil {
			if err := a.runHostBatch(ctx, effectiveCalls, rerun); err != nil {
				return false, err
			}
		} else {
			for i, call := range effectiveCalls {
				if call.Name == "vision" && turnWorkspace.InspectImages == nil {
					if p, ok := a.Provider.(interface{ UnavailableVisionResult(context.Context) string }); ok {
						if err := a.recordSkipped(call, "error", p.UnavailableVisionResult(ctx)); err != nil {
							return false, err
						}
						continue
					}
				}
				if visionRequired && call.Name != "vision" {
					reason := model.ToolExecutionFailure(call.Name, "Only Vision can be called while attached images are pending.", "Call Vision for the pending images before using other tools.")
					if err := a.recordSkipped(call, "error", reason); err != nil {
						return false, err
					}
					continue
				}
				if err := a.handle(ctx, &turnWorkspace, &effectiveCalls[i], catalog, seenInstructions, learned, delivery, &permissionTurn, &lifecycle); err != nil {
					return false, err
				}
			}
		}
		for _, m := range a.Session.BatchApprovalFeedback() {
			a.Print("┋ " + m.Content + "\n")
		}
		if err := lifecycle.finishBatch(ctx, effectiveCalls); err != nil {
			return false, err
		}
		if lifecycle.stop != nil {
			a.notifyHook("warning", "A hook ended the turn: "+*lifecycle.stop)
			return true, a.appendReply(model.Message{Role: "assistant"}, progress, false)
		}
		maps.Copy(seenInstructions, learned)
		maps.Copy(delivery.current, delivery.batch)
		return false, nil
	}
	if len(rerunIDs) > 0 {
		visionRequired = textOnlyVision && len(a.pendingVisionIDs()) > 0
		var stopped bool
		err := a.Session.ReplayAmbiguous(rerunIDs, func(calls []model.Call) error {
			var err error
			stopped, err = executeBatch(ctx, calls, true)
			return err
		})
		if err != nil || stopped {
			return err
		}
	}
	turnCtx := ctx
	for step := checkpoint.Step; a.Workspace.MaxAgentSteps == 0 || step < a.Workspace.MaxAgentSteps; {
		if err = ctx.Err(); err != nil {
			return err
		}
		journalStep = step
		if submitted && a.ShouldYield != nil && a.ShouldYield() {
			if err := journalProgress(step, false); err != nil {
				return err
			}
			held := session.UpdateTurn{Step: step, System: system, StartNote: startNote, TeamNote: teamNote}
			if err := a.Session.YieldRequest(*progress.summaryAt(time.Now()), held); err != nil {
				return err
			}
			return ErrTurnYielded
		}
		if a.Observer != nil {
			a.Observer.BeginStep(step + 1)
		}
		reportStart := step == 0 && !resume && a.children != nil && a.children.delivering
		if (step > checkpoint.Step || reportStart) && a.UpdateRestart != nil && a.UpdateRestart.Pending() && !a.Workspace.RunningShellJobs() {
			var approval <-chan struct{}
			if a.children != nil {
				approval = a.children.watchApproval()
			}
			if err := a.UpdateRestart.Pause(ctx, a.Session.ID(), approval, func() error {
				saved := session.UpdateTurn{Step: step, System: system, StartNote: startNote, TeamNote: teamNote}
				if reportStart && a.children.lastRequestPrefix != nil {
					// The report extends the last parent request. Preserve the
					// instructions and roster that preceded its signed messages.
					saved = *a.children.lastRequestPrefix
				}
				return a.Session.CheckpointRequest(*progress.summaryAt(time.Now()), saved)
			}); err != nil {
				return err
			}
		}
		if a.UpdateRestart != nil && a.children != nil {
			a.children.lastRequestPrefix = &session.UpdateTurn{System: system, StartNote: startNote, TeamNote: teamNote}
		}
		ctx := netdiag.WithPosition(turnCtx, turnID, uint64(step)+1, a.parentAgent != nil)
		reply, err := request(ctx, false)
		if err := progress.capture.wait(); err != nil {
			return err
		}
		if submitted && errors.Is(err, model.ErrContextOverflow) {
			if _, err := compact(ctx, 0, nil); err != nil {
				return err
			}
			if err := ctx.Err(); err != nil {
				return err
			}
			reply, err = request(ctx, true)
		}
		if a.AssistantTextDone == nil {
			a.Print("\n")
		}
		if errors.Is(err, ErrCompactionCancelled) {
			return err
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, ErrRetryOnSelectedModel) {
			// Normal preference changes wait until the next turn. Recovery
			// explicitly replaces the selection for this pending request.
			if c, ok := a.Provider.(*provider.Client); ok {
				var finish func()
				turnCtx, finish = c.BeginTurnSelection(turnCtx)
				defer finish()
				ctx = turnCtx
			}
			if gatewayEffort != "" {
				gatewayEffort = effortProvider.GatewayTurnEffort(ctx)
			}
			continue
		}
		if errors.Is(err, session.ErrSteered) {
			continue
		}
		if errors.Is(err, model.ErrOutputLimit) && reply.OutputCut != nil {
			if partial.Len() == 0 && reply.Content != "" && a.AssistantText != nil {
				a.AssistantText(reply.Content)
				if a.AssistantTextDone != nil {
					a.AssistantTextDone()
				}
			}
			noStepLeft := a.Workspace.MaxAgentSteps != 0 && step+1 >= a.Workspace.MaxAgentSteps
			// A provider tool already ran. Retrying the cut reply could repeat its effects.
			if reply.OutputCut.ProviderExecuted || recovery.Consecutive >= 2 || len(reply.Calls) == 0 && noStepLeft {
				turnTrace.Line("agent", "event=provider_completion_blocked turn_id=%d step_id=%d finish_reason=length tool_calls=%d", turnID, step+1, len(reply.Calls))
				reason := reply.OutputLimitStop(recovery.Consecutive + 1)
				reply.Calls = nil
				reply.OutputCut = nil
				if reply.Content != "" {
					reply.Content += "\n\n"
				}
				reply.Content += reason
				if saveErr := a.appendReply(reply, progress, true); errors.Is(saveErr, session.ErrSteered) {
					continue
				} else if saveErr != nil {
					return saveErr
				}
				if a.TurnFailureText != nil {
					a.TurnFailureText(model.ErrOutputLimit, reason)
				} else {
					a.Print(reason + "\n")
				}
				return model.ErrOutputLimit
			}
			err = nil
		}
		if errors.Is(err, errMalformedCallLimit) {
			final := model.Message{Role: "assistant", Content: err.Error()}
			if saveErr := a.appendReply(final, progress, true); errors.Is(saveErr, session.ErrSteered) {
				continue
			} else if saveErr != nil {
				return saveErr
			}
			if a.TurnFailureText != nil {
				a.TurnFailureText(err, final.Content)
			}
			return err
		}
		if err != nil {
			var change *RecoveryPickerRequest
			if errors.As(err, &change) {
				if resume {
					messages := a.Session.Messages()
					for i := len(messages) - 1; i >= 0; i-- {
						if messages[i].Role == "user" {
							change.Prompt = messages[i]
							break
						}
					}
				} else {
					change.Prompt = model.Message{Role: "user", Content: prompt, Images: images, SkillSpans: spans}
				}
			}
			if a.Profile != "" && progress.providerFailure != nil && errors.Is(err, progress.providerFailure) {
				a.stopFailure(ctx, err)
			}
			return err
		}
		if visionRequired && len(reply.Calls) == 0 {
			return errors.New("required vision tool call missing")
		}
		if len(reply.Calls) > 0 {
			reply, err = projectCallIDs(reply, a.Session.Messages())
			for i, call := range reply.Calls {
				if call.Name == "shell" && call.ArgumentError == "" {
					reply.Calls[i] = workspace.NormalizeShellCall(call)
				}
			}
		}
		if err != nil {
			return err
		}
		if reply.DuplicateHostedStep {
			if err := a.Session.ClearDuplicateStepRetry(); err != nil {
				return err
			}
			partial.Reset()
			continue
		}
		if reply.Gateway != nil && reply.Gateway.Continue && len(reply.Calls) == 0 && reply.OutputCut == nil {
			if err := a.appendReply(reply, progress, false); errors.Is(err, session.ErrSteered) {
				continue
			} else if err != nil {
				return err
			}
			observe(reply)
			partial.Reset()
			step++
			continue
		}
		blankReply := len(reply.Calls) == 0 && reply.OutputCut == nil && !continuedText && strings.Trim(reply.Content, " \t\r\n") == ""
		emptyOther := blankReply && reply.OtherFinish != nil
		stepAvailable := a.Workspace.MaxAgentSteps == 0 || step+1 < a.Workspace.MaxAgentSteps
		placeholder := false
		if blankReply && !emptyOther {
			if silentSteps >= 2 && !askedSummary {
				reply.Role = model.SummaryRequestRole
			} else {
				reply.Content = "Done."
				placeholder = true
			}
		}
		if reply.Role == "assistant" && len(reply.Calls) == 0 && reply.OutputCut == nil && !placeholder && !emptyOther && stepAvailable {
			if err := a.checkStopHook(ctx, &reply, stopContinuations); err != nil {
				return err
			}
		}
		if a.PlaceSteering != nil && reply.Role == "assistant" && len(reply.Calls) == 0 && reply.OutputCut == nil {
			if placed, err := a.PlaceSteering(reply.Content); err != nil {
				return err
			} else if placed {
				partial.Reset()
				step++
				continue
			}
		}
		if emptyOther && !emptyNudged && stepAvailable && a.children != nil {
			mail, err := a.receiveReport(&reply)
			if errors.Is(err, session.ErrSteered) {
				continue
			}
			if err != nil {
				return err
			}
			if mail != "" {
				partial.Reset()
				step++
				continue
			}
		}
		var emptyNotice string
		if emptyOther {
			reason := "finish reason: other"
			if *reply.OtherFinish != "" {
				reason = "provider reason: " + *reply.OtherFinish
			}
			emptyNotice = "The model stopped without a reply (" + reason + "). "
			if !emptyNudged && stepAvailable {
				reply.Role = model.SummaryRequestRole
				emptyNotice += "Asking it to continue."
			} else {
				emptyNotice += "Continue with a follow-up prompt if needed."
				reply.Content = emptyNotice
				reply.Gateway = nil
			}
		}
		if err = a.appendReply(reply, progress, emptyOther && reply.Role == "assistant"); err != nil {
			if errors.Is(err, session.ErrSteered) {
				continue
			}
			return err
		}
		if emptyOther {
			event := "empty_reply_nudge"
			if reply.Role == "assistant" {
				event = "empty_reply_failed"
			}
			trace := debugtrace.OpenContext(ctx, a.Profile)
			trace.Line("agent", "event=%s turn_id=%d step_id=%d provider_finish_reason=%s after_nudge=%t", event, turnID, step+1, *reply.OtherFinish, emptyNudged)
			trace.Close()
			if reply.Role == "assistant" {
				failure := errors.New(emptyNotice)
				if a.TurnFailureText != nil {
					a.TurnFailureText(failure, emptyNotice)
				}
				return failure
			}
			a.operationalNotice(emptyNotice)
		}
		observe(reply)
		recovery.Observe(reply)
		partial.Reset()
		if reply.Role == model.StopContinuationRole && a.AssistantText != nil {
			a.AssistantText("\n")
		}
		if reply.Role == model.SummaryRequestRole || reply.Role == model.StopContinuationRole {
			step++
			continue
		}
		if placeholder {
			emit(reply.Content)
			if a.AssistantTextDone != nil {
				a.AssistantTextDone()
			}
		}
		if reply.OutputCut != nil {
			client, ok := a.Provider.(*provider.Client)
			low := recovery.LowerEffort && ok && client.WillLowerEffort(ctx)
			a.operationalNotice(reply.OutputLimitNotice(low))
		}
		if len(reply.Calls) == 0 && reply.OutputCut == nil {
			return nil
		}
		stopped, err := executeBatch(ctx, reply.Calls, false)
		if err != nil || stopped {
			return err
		}
		step++
	}
	summary := progress.summaryAt(time.Now())
	summary.Failed = true
	if err := a.Session.Append(model.Message{Role: "assistant", Content: ErrStepLimit.Error(), WorkspaceCaptures: progress.capture.end(), TurnSummary: summary}); err != nil {
		return err
	}
	if a.TurnFailureText != nil {
		a.TurnFailureText(ErrStepLimit, ErrStepLimit.Error())
	}
	return ErrStepLimit
}

func (a *Agent) authorize(ctx context.Context, mode, mcpDecision, hookDecision, retry string, action *workspace.Action, permissionTurn *permissions.Turn, ownSession bool) (bool, string, error) {
	var err error
	decide := func(mode string, review permissions.Reviewer, remember bool) (bool, string, error) {
		// Only a person can resolve an unavailable automatic review.
		// Delegated ask-mode requests still use the parent's approval channel.
		if mode == "auto" && (a.parentApproval != nil || a.HookSurface == "ask") {
			return permissionTurn.Decide(ctx, mode, action, review, nil)
		}
		var parentReason string
		allowed, why, err := permissionTurn.Decide(ctx, mode, action, review, func(ctx context.Context, action *workspace.Action, reason string) (bool, error) {
			if a.parentApproval == nil {
				return a.prompt(ctx, action, reason, remember)
			}
			var ok bool
			var e error
			ok, parentReason, e = a.parentApproval(ctx, action, reason)
			return ok, e
		})
		if parentReason != "" {
			why = parentReason
		}
		return allowed, why, err
	}
	if held := permissionTurn.Preserved(mode, action); held.Result != "" {
		a.recordReusedReview(ctx, action.Call, held)
		return false, held.Result, nil
	}
	fileDecision := ""
	fileReason := "Configured file permission allow rule"
	readDisclosure := false
	if target, read := a.Workspace.ReadRuleTarget(action); (read || action.Edit != nil) && mode != "full-access" {
		rules, err := a.permissionRules(a.Workspace, mode)
		if err != nil {
			return false, "Cannot read configured permission rules: " + err.Error(), nil
		}
		if read {
			fileDecision = rules.BuiltinDecision(action.Call.Name, target)
		} else {
			grants := a.SessionGrants()
			covers := func(tool, path string) bool {
				return slices.ContainsFunc(grants, func(g permissions.Grant) bool { return g.AllowsFileTarget(tool, path) })
			}
			fileDecision = action.MutationRuleDecision(rules, func(path string) bool {
				if !covers(action.Call.Name, path) {
					return false
				}
				fileReason = "Approved session grant"
				return true
			})
			if fileDecision != "deny" && !action.Edit.Created {
				readRule := rules.BuiltinDecision("read_file", action.Edit.Path)
				readDisclosure = readRule == "deny" || (readRule == "ask" && !covers("read_file", action.Target))
				if action.Edit.Unchanged() {
					fileReason = "File already has the requested contents"
					fileDecision = "allow"
					if readDisclosure {
						fileDecision = "ask"
					}
				}
			}
		}
		if fileDecision == "deny" {
			return false, permissions.PolicyDenied(action.Call.Name), nil
		}
	}
	var configured profile.Rule
	tool := action.PermissionTool()
	sessionTool := tool == "read_tool_result" || tool == "ask_user_question"
	skillTarget, skillAction := action.SkillPermissionTarget()
	if (tool == "shell" || skillAction || tool == "terminal" || sessionTool) && mode != "full-access" && a.Profile != "" {
		rules, err := profile.EffectivePermissionRules(a.Profile, a.Workspace.LaunchDirectory, a.Workspace.RepositoryRoot)
		if err != nil {
			return false, "Cannot read configured permission rules: " + err.Error(), nil
		}
		switch {
		case tool == "shell":
			configured = permissions.CommandRule(rules, a.Workspace.Root, action.Target, action.ShellCommand())
		case tool == "terminal":
			configured = rules.MatchingRule(tool, tool, action.Call.Name)
		case skillAction:
			configured = rules.MatchingRule(tool, "skill", skillTarget)
		default:
			configured = rules.MatchingRule(tool, tool, action.Target)
		}
		if configured.Action == "deny" {
			return false, permissions.PolicyDenied(tool), nil
		}
	}
	checkFetch := action.Call.Name == "web_fetch" && (mode != "full-access" || hookDecision == "ask")
	var fetchDecision string
	if checkFetch {
		var rules profile.PermissionRules
		if a.Profile != "" {
			rules, err = profile.EffectivePermissionRules(a.Profile, a.Workspace.LaunchDirectory, a.Workspace.RepositoryRoot)
			if err != nil {
				return false, "Cannot read configured permission rules: " + err.Error(), nil
			}
		}
		fetchDecision = rules.WebFetchDecision(action.Target)
		if fetchDecision == "deny" {
			return false, permissions.PolicyDenied("web_fetch"), nil
		}
	}
	allowed := false
	reason := "Approved session grant"
	visionDecision := ""
	if action.Call.Name == "vision" && (mode != "full-access" || hookDecision == "ask") {
		var rules profile.PermissionRules
		if a.Profile != "" {
			rules, err = profile.EffectivePermissionRules(a.Profile, a.Workspace.LaunchDirectory, a.Workspace.RepositoryRoot)
			if err != nil {
				return false, "Cannot read configured permission rules: " + err.Error(), nil
			}
		}
		visionDecision = visionRuleDecision(rules, action, a.SessionGrants())
		if visionDecision == "deny" {
			return false, permissions.PolicyDenied("vision"), nil
		}
	}
	if ownSession && (action.Edit != nil || mode != "full-access" || hookDecision == "ask") && a.Session.HasSavedRules() {
		if action.IsMCPCall() {
			// Preserve imported denials, but require a server-bound rule for automatic approval.
			_, raw := action.MCPPermissionIdentity()
			if a.Session.RuleDecision(permissions.FXDynamicKey(action.Call.Name, raw)) == "deny" {
				return false, permissions.PolicyDenied(action.Call.Name), nil
			}
		}
		if key, grantable := permissions.ExactActionKey(action); key.Kind != "" {
			decision := a.Session.RuleDecision(key)
			legacy := action.LegacyShellAction()
			if legacy != nil {
				previousKey, _ := permissions.ExactActionKey(legacy)
				previousDecision := a.Session.RuleDecision(previousKey)
				if previousDecision == "deny" {
					return false, permissions.PolicyDenied(action.Call.Name), nil
				}
				if decision == "" {
					decision = previousDecision
				} else {
					legacy = nil
				}
			}
			switch decision {
			case "deny":
				return false, permissions.PolicyDenied(action.Call.Name), nil
			case "allow":
				if grantable && mcpDecision != "ask" && hookDecision != "ask" && retry == "" && a.parentApproval == nil {
					if legacy != nil {
						*action = *legacy
					}
					return true, "Approved saved-session rule", nil
				}
			}
		}
	}
	// An explicit session grant can satisfy a configured ask. A fresh
	// hook request, uncertain retry or shell reload still needs a decision.
	// Mutations check each affected path separately above.
	if configured.Action == "ask" || fileDecision == "ask" || fetchDecision == "ask" || hookDecision == "ask" {
		remember := retry == "" && hookDecision != "ask" && action.CanRemember()
		if remember && action.Edit == nil && mcpDecision != "ask" && visionDecision != "ask" {
			for _, grant := range a.SessionGrants() {
				if grant.Allows(action) {
					return true, "Approved session grant", nil
				}
			}
		}
		return decide("ask", nil, remember)
	}
	if checkFetch {
		if retry != "" {
			return decide("ask", nil, false)
		}
		if fetchDecision == "allow" {
			return true, "Configured web_fetch domain allow rule", nil
		}
		for _, grant := range a.SessionGrants() {
			if grant.Allows(action) {
				return true, "Approved session grant", nil
			}
		}
		return decide("ask", nil, true)
	}
	if sessionTool && retry == "" {
		if tool == "ask_user_question" {
			return true, "Ask for a decision", nil
		}
		return true, "Read previously available session output", nil
	}
	if fileDecision == "allow" && retry == "" {
		return true, fileReason, nil
	}
	if visionDecision == "ask" {
		return decide("ask", nil, retry == "")
	}
	if visionDecision == "session" && retry == "" {
		return true, "Approved session grant", nil
	}
	if visionDecision == "allow" && retry == "" {
		return true, "Configured vision allow rule", nil
	}
	if mcpDecision == "ask" {
		mode = "ask"
	}
	if retry == "" && mcpDecision != "ask" && action.Edit == nil && action.CanRemember() {
		for _, g := range a.SessionGrants() {
			if g.Allows(action) {
				allowed = true
				break
			}
		}
	}
	if retry == "" && mcpDecision == "allow" {
		allowed, reason = true, "Configured MCP allow rule"
	}
	if !allowed && retry == "" && configured.Action == "allow" {
		allowed = true
		reason = "Configured allow rule: " + permissions.RuleText(configured)
	}
	if !allowed && retry == "" && hookDecision == "allow" && mcpDecision != "ask" {
		return true, "Approved by PreToolUse hook", nil
	}
	if !allowed {
		var review permissions.Reviewer
		if a.Provider != nil {
			review = a.review
		}
		if readDisclosure && action.Routine {
			// A quick approval of a reversible write would skip the read disclosure review.
			copy := *action
			copy.Routine = false
			action = &copy
		}
		allowed, reason, err = decide(mode, review, retry == "" && action.CanRemember())
	}
	return allowed, reason, err
}

const modeChangedDuringReview = "The permission mode changed while this tool was being checked. Submit the call again under the current mode."

func (a *Agent) canShowEditLines(w *workspace.Workspace, mode string, failure *workspace.EditMatchFailure) bool {
	if !w.AllowsAgentTool("read_file") {
		return false
	}
	if mode == "full-access" {
		return true
	}
	decision := w.ToolRules.BuiltinDecision("read_file", failure.Path)
	if decision == "deny" {
		return false
	}
	if decision == "allow" || slices.ContainsFunc(a.SessionGrants(), func(g permissions.Grant) bool {
		return g.AllowsFileTarget("read_file", failure.Target)
	}) {
		return true
	}
	return decision != "ask" && mode == "auto" && failure.InWorkspace
}

func (a *Agent) permissionRules(w *workspace.Workspace, mode string) (profile.PermissionRules, error) {
	if a.Profile == "" || mode == "full-access" {
		return nil, nil
	}
	return profile.EffectivePermissionRules(a.Profile, w.LaunchDirectory, w.RepositoryRoot)
}

func (a *Agent) handle(ctx context.Context, w *workspace.Workspace, effective *model.Call, catalog []workspace.Skill, seen, learned map[string]bool, delivery scopedDelivery, permissionTurn *permissions.Turn, lifecycle *toolHooks) error {
	call := *effective
	ctx = context.WithValue(ctx, approvalFeedbackKey{}, approvalFeedbackTarget{a.Session, call.ID})
	outerName := call.Name
	if call.ArgumentError == "" {
		call = workspace.CarriedTool(call)
		if w.MCP != nil && strings.HasPrefix(call.Name, "mcp_") {
			call.MCPServer, call.MCPTool, call.MCPTitle = w.MCP.ToolNames(call.Name)
		}
		if outerName == "toolbox" && call.Name == "shell" {
			call = workspace.NormalizeShellCall(call)
		}
		*effective = call
	}
	if a.ToolEvent != nil {
		a.ToolEvent(call, "", "started", "", nil)
	}
	if !a.groupsTool(call) && (call.Name != "ask_user_question" || a.ShowQuestionResult == nil) {
		a.Print(fmt.Sprintf("\n[%s] %s\n", call.Name, call.Arguments))
	}
	if err := ctx.Err(); err != nil {
		return a.recordSkipped(call, "cancelled", err.Error())
	}
	if call.ArgumentError != "" {
		return a.recordSkipped(call, "error", call.ArgumentError)
	}
	mode := a.PermissionMode()
	rules, err := a.permissionRules(w, mode)
	if err != nil {
		return a.recordSkipped(call, "denied", "Cannot read configured permission rules: "+err.Error())
	}
	current := *w
	current.ToolRules = rules
	w = &current
	if !w.AllowsAgentTool(outerName) || (!strings.HasPrefix(call.Name, "mcp_") && !w.AllowsAgentTool(call.Name)) || slices.Contains(w.AgentTools, "!"+call.Name) {
		return a.recordSkipped(call, "denied", permissions.PolicyDenied(call.Name))
	}
	if outerName == "toolbox" && w.MCP == nil && strings.HasPrefix(call.Name, "mcp_") {
		return a.recordSkipped(call, "error", model.ToolNotInToolbox(call.Name).Error())
	}
	mcpDecision := ""
	if w.MCP != nil && (call.Name == "toolbox" || call.Name == "shell" || strings.HasPrefix(call.Name, "mcp_")) {
		w.MCP.HiddenTool = func(tool string) bool {
			return slices.Contains(w.AgentTools, "!"+tool) || rules.DenyAll(tool)
		}
		if call.Name == "shell" && w.ShellSteering != nil {
			var observer mcp.Observer
			if a.Observer != nil {
				observer = a.Observer.MCPObserver()
			}
			w.ShellSteering.Call = func(ctx context.Context, target, args string) mcpbridge.Reply {
				if observer != nil {
					ctx = mcp.WithObserver(ctx, observer)
				}
				return a.shellMCP(ctx, w, call.ID, permissionTurn, target, args)
			}
		}
		if strings.HasPrefix(call.Name, "mcp_") {
			mcpDecision = rules.Decision(call.Name, call.Name)
		}
		if mcpDecision == "deny" {
			if outerName == "toolbox" && rules.DenyAll(call.Name) {
				return a.recordSkipped(call, "error", model.ToolNotInToolbox(call.Name).Error())
			}
			return a.recordSkipped(call, "denied", permissions.PolicyDenied(call.Name))
		}
	}
	lifecycle.carried = outerName != call.Name
	pre, err := lifecycle.dispatch(ctx, "PreToolUse", call, nil)
	if err != nil {
		return a.recordSkipped(call, "cancelled", err.Error())
	}
	if pre.Stop != nil {
		return a.recordSkipped(call, "cancelled", "A hook ended the turn: "+*pre.Stop)
	}
	if pre.Decision == "deny" {
		reason := "A hook blocked this call."
		if pre.Reason != nil {
			reason = *pre.Reason
		}
		if pre.DecidedBy != nil {
			a.notifyHook("warning", fmt.Sprintf("Hook %s blocked %s: %s", *pre.DecidedBy, call.Name, reason))
		}
		return a.recordSkipped(call, "denied", reason)
	}
	if raw, ok := pre.UpdatedInput.(json.RawMessage); ok {
		call.Arguments = string(raw)
		call.OriginalControlArgs = ""
		*effective = call
	}
	if call.Name == "subagent" && a.children != nil {
		return a.sendChildMessage(ctx, call, lifecycle)
	}
	if h := a.children; h != nil {
		h.setAcceptDirect(true)
		defer h.setAcceptDirect(false)
	}
	originalMode := mode
	var action, previous *workspace.Action
	var previousRules profile.PermissionRules
	var reason, retry string
	var newInstructions bool
	for {
		if previous != nil {
			w.ToolRules, err = a.permissionRules(w, originalMode)
			if err != nil {
				return a.recordSkipped(call, "denied", "Cannot read configured permission rules: "+err.Error())
			}
			if !w.AllowsAgentTool(outerName) || !w.AllowsAgentTool(call.Name) {
				return a.recordSkipped(call, "denied", permissions.PolicyDenied(call.Name))
			}
		}
		action, err = w.PrepareWithSkills(ctx, call, catalog)
		if err != nil {
			if ctx.Err() != nil {
				return a.recordSkipped(call, "cancelled", ctx.Err().Error())
			}
			if errors.Is(err, workspace.ErrMutationPolicyDenied) {
				return a.recordSkipped(call, "denied", permissions.PolicyDenied(call.Name))
			}
			var match *workspace.EditMatchFailure
			if errors.As(err, &match) {
				message := match.Error()
				if a.canShowEditLines(w, mode, match) {
					message = match.WithLines()
				}
				return a.recordSkipped(call, "error", message)
			}
			var failure *workspace.FileToolFailure
			if errors.As(err, &failure) || previous != nil {
				return a.recordSkipped(call, "error", err.Error())
			}
			var unknown *workspace.UnknownShellSession
			if errors.As(err, &unknown) && (mode != "full-access" || pre.Decision == "ask") && a.Session.RuleDecision(permissions.ShellControlKey(call)) == "deny" {
				return a.recordSkipped(call, "denied", permissions.PolicyDenied(call.Name))
			}
			if errors.As(err, &unknown) && slices.Contains(a.EndedTerminals(), unknown.ID) {
				envelope, _ := json.Marshal(map[string]any{"error": map[string]any{"tool": "shell", "code": "TerminalEnded", "session_id": unknown.ID, "retryable": false, "message": "This terminal ended with its gx session owner. Start a new terminal with shell action run and tty true."}})
				return a.recordSkipped(call, "error", string(envelope))
			}
			return a.recordSkipped(call, "invalid", err.Error())
		}
		if previous != nil {
			if a.PermissionMode() != originalMode {
				return a.recordSkipped(call, "cancelled", modeChangedDuringReview)
			}
			if previous.SameMutationPreview(action) && slices.Equal(previousRules, w.ToolRules) {
				break
			}
		}
		if (action.Edit != nil || action.Call.Name == "shell") && delivery.needsReview(action.ScopedRules) {
			if err := a.Session.DeferForInstructions(call, delivery.notes(action.ScopedRules)); err != nil {
				return err
			}
			if a.Observer != nil {
				a.Observer.ToolResult(call, "deferred", session.DeferredForInstructions)
			}
			if a.ToolEvent != nil {
				a.ToolEvent(call, action.Target, "deferred", session.DeferredForInstructions, nil)
			}
			return nil
		}
		newInstructions = len(action.ScopedRules) == 0 && !seen[action.Instructions]
		if newInstructions {
			if action.Edit != nil || action.Call.Name == "shell" {
				learned[action.Instructions] = true
				return a.recordSkipped(call, "cancelled", "Read the applicable project instructions below and revise or resubmit the edit.\n"+action.Instructions)
			}
		}
		// Session.StartAt records the submitted call. Compare that same call
		// during recovery, even when preparation typed its arguments for review.
		submitted := *action
		submitted.Call = call
		mode = originalMode
		retry = a.repeatOf(&submitted)
		if retry != "" {
			mode = "ask"
			a.Print("An earlier operation has an unknown outcome. Inspect its effects before approving this retry.\n")
		}
		permissionCtx := ctx
		var decision string
		if a.Observer != nil {
			a.Observer.BeginPermission(call)
			permissionCtx = context.WithValue(ctx, observedDecisionKey{}, &decision)
		}
		var allowed bool
		allowed, reason, err = a.authorize(permissionCtx, mode, mcpDecision, pre.Decision, retry, action, permissionTurn, true)
		if a.Observer != nil {
			switch {
			case errors.Is(err, ErrApprovalUnavailable):
				decision = "permission_required"
			case err != nil:
				decision = ""
			case !allowed && reason == permissions.PolicyDenied(call.Name):
				decision = "policy_denied"
			case !allowed:
				decision = "deny"
			case decision == "":
				decision = "once"
			}
			a.Observer.EndPermission(call, decision, err)
		}
		var ended *workspace.ShellInputEnded
		if errors.As(err, &ended) || errors.Is(err, permissions.ErrMutationScope) {
			return a.recordSkipped(call, "error", err.Error())
		}
		if errors.Is(err, ErrApprovalUnavailable) {
			return errors.Join(err, a.recordSkipped(call, "denied", permissions.ApprovalRequired(call.Name)))
		}
		if err != nil {
			return a.recordSkipped(call, "cancelled", err.Error())
		}
		if !allowed {
			return a.recordSkippedResult(call, "denied", session.ToolResultRecord{Text: reason, ReviewFeedback: permissions.IsReviewFeedback(reason)})
		}
		if err = ctx.Err(); err != nil {
			return a.recordSkipped(call, "cancelled", err.Error())
		}
		if a.PermissionMode() != originalMode {
			return a.recordSkipped(call, "cancelled", modeChangedDuringReview)
		}
		if action.Edit == nil || originalMode == "full-access" && retry == "" && pre.Decision != "ask" {
			break
		}
		previous, previousRules = action, w.ToolRules
	}
	if err := lifecycle.capture.reach(a, action); err != nil {
		return err
	}
	if err = a.Session.StartAt(call, reason, action.Target, retry); err != nil {
		return err
	}
	if call.Name == "ask_user_question" {
		return a.askQuestions(ctx, action, lifecycle)
	}
	if action.ResultRead != nil {
		return a.readToolResult(ctx, action, lifecycle)
	}
	execCtx := ctx
	if report := a.MCPProgress; report != nil && strings.HasPrefix(call.Name, "mcp_") {
		execCtx = mcp.WithProgress(execCtx, func(text string) { report(call.ID, text) })
	}
	if strings.HasPrefix(call.Name, "mcp_") || call.Name == "toolbox" {
		execCtx = mcp.WithToolCallID(execCtx, call.ID)
		if a.Observer != nil {
			execCtx = mcp.WithObserver(execCtx, a.Observer.MCPObserver())
		}
	}
	if a.ToolExecuting != nil {
		a.ToolExecuting(call)
	}
	if a.Observer != nil {
		a.Observer.BeginTool(call, lifecycle.rerun)
		if call.Name == "vision" {
			execCtx = model.WithVisionRequestObserver(execCtx, observeVisionRequest(a.Observer, call.ID))
		}
	}
	output, runErr := action.Execute(execCtx)
	// Keep a filesystem diagnostic valid JSON. Deliver any new project instructions
	// with the next successful read of this scope.
	var fileFailure *workspace.FileToolFailure
	if newInstructions && !errors.As(runErr, &fileFailure) {
		learned[action.Instructions] = true
		output += "\nApplicable project instructions:\n" + action.Instructions
	}
	status := "completed"
	edit := action.Edit
	if edit.Unchanged() {
		edit = nil
	}
	var protocol *mcp.ToolProtocolError
	modelOutput := output
	if action.CommandFailed {
		status = "error"
	}
	if runErr != nil {
		status = "error"
		edit = nil
		// A cancelled command with captured output already contains its error in the shell result.
		if action.CommandResult == nil || !errors.Is(runErr, ctx.Err()) {
			output = strings.TrimSpace(output + "\n" + runErr.Error())
		}
		if errors.As(runErr, &protocol) {
			modelOutput = strings.TrimSpace(modelOutput + "\n" + protocol.Diagnostic())
		}
		if ctx.Err() != nil || errors.Is(runErr, mcp.ErrInputCancelled) {
			status = "cancelled"
		}
		if errors.Is(runErr, workspace.ErrEditDurability) {
			status = "uncertain"
		}
	}
	record := session.ToolResultRecord{Images: action.MCPImages, Text: output, Edit: edit, Usage: action.Usage, CommandResult: action.CommandResult}
	if w.MCP != nil && strings.HasPrefix(call.Name, "mcp_") && call.MCPTool == "" {
		if server, tool, title := w.MCP.ToolNames(call.Name); tool != "" {
			call.MCPServer, call.MCPTool, call.MCPTitle = server, tool, title
			record.MCPIdentity = &session.MCPToolIdentity{Server: server, Tool: tool, Title: title}
		}
	}
	if action.Call.Name == "read_file" {
		record.FullFileView = runErr == nil && action.FullFileView && toolOutputFits(call.Name, output, a.Workspace.MaxToolResultBytes)
		if action.ReadImage != nil {
			record.Images = []model.Image{*action.ReadImage}
		}
	} else if action.VisionResult != nil && status != "cancelled" {
		record = visionRecord(*action.VisionResult)
	} else if protocol != nil {
		record.Text, record.DisplayError = modelOutput, output
	}
	if !errors.As(runErr, &fileFailure) {
		record.RuleNotes = delivery.notes(action.ScopedRules)
	}
	if a.Observer != nil {
		a.Observer.EndTool(call, status, record.Text, "", record.Usage)
	}
	output, err = lifecycle.finish(ctx, call, status, record)
	if err == nil && action.VisionResult != nil && status != "cancelled" {
		a.visionNotice(*action.VisionResult)
	}
	if err != nil {
		return err
	}
	var patch string
	var summary *session.EditSummary
	if edit != nil {
		text, stats := session.FormatEditWithSummary(*edit)
		patch, summary = text, &stats
	}
	if a.ToolEvent != nil {
		if protocol != nil && record.DisplayError == output {
			call.MCPFailureCause = record.DisplayError
		}
		a.ToolEvent(call, action.Target, status, output, summary)
	}
	if errors.Is(runErr, mcp.ErrInputCancelled) {
		return context.Canceled
	}
	if a.groupsTool(call) {
		return nil
	}
	if call.Name == "shell" && runErr == nil {
		var result struct {
			Output      string
			QuietNotice string `json:"quiet_notice"`
			ExitCode    *int   `json:"exit_code"`
			Signal      int
			Error       string
			State       string
			SessionID   string `json:"session_id"`
			Truncated   bool
		}
		if err := json.Unmarshal([]byte(output), &result); err == nil {
			a.printToolResult(result.Output, false)
			if result.Truncated {
				a.Print("\n[output truncated]")
			}
			if result.QuietNotice != "" {
				a.Print("\n" + result.QuietNotice + "\n")
			}
			if result.Error != "" {
				a.Print("\n[" + result.Error + "]\n")
			}
			if result.ExitCode != nil {
				a.Print(fmt.Sprintf("\n[exit %d]\n", *result.ExitCode))
			} else if result.Signal != 0 {
				a.Print(fmt.Sprintf("\n[signal %d]\n", result.Signal))
			} else {
				a.Print(fmt.Sprintf("\n[%s %s]\n", result.State, result.SessionID))
			}
		} else {
			a.printToolResult(output+"\n", status != "completed")
		}
	} else {
		a.printToolResult(output+"\n", status != "completed")
	}
	if edit != nil {
		a.Print(patch + "\n")
	}
	return nil
}

func (a *Agent) recordSkipped(call model.Call, status, reason string) error {
	return a.recordSkippedResult(call, status, session.ToolResultRecord{Text: reason})
}

func (a *Agent) recordSkippedResult(call model.Call, status string, result session.ToolResultRecord) error {
	reason := result.Text
	if !a.groupsTool(call) {
		display := reason
		if status == "denied" {
			display = permissions.DenialSummary(reason)
		}
		a.printToolResult(display+"\n", true)
	}
	if err := a.Session.SkipWithResult(call, status, result); err != nil {
		return err
	}
	if err := a.journalToolResult(call, status, result); err != nil {
		return err
	}
	if a.Observer != nil {
		a.Observer.ToolResult(call, status, reason)
	}
	if a.ToolEvent != nil {
		a.ToolEvent(call, "", status, reason, nil)
	}
	return nil
}

func (a *Agent) operationalNotice(message string) {
	if a.OperationalNotice != nil {
		a.OperationalNotice(message)
	} else if a.Notice != nil {
		a.Notice(message)
	} else {
		a.Print(message + "\n")
	}
}
