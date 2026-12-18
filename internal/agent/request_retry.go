package agent

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"gx/internal/debugtrace"
	"gx/internal/model"
	"gx/internal/netdiag"
	"gx/internal/profile"
	"gx/internal/provider"
	"gx/internal/session"
)

// RecoveryPickerRequest returns a failed interactive prompt to its composer.
type RecoveryPickerRequest struct {
	Prompt       model.Message
	Query        string
	UseGeminiKey bool
}

func (r *RecoveryPickerRequest) Error() string {
	if r.UseGeminiKey {
		return "use a Gemini API key"
	}
	return "switch to another model"
}

func retryDelay(r *session.RequestRetry, failure *model.RetryFailure) (delay, budgetCost time.Duration) {
	if failure.Cause == "offline" {
		steps := [...]time.Duration{time.Second, 2 * time.Second, 5 * time.Second}
		d := steps[min(max(0, r.Offline), len(steps)-1)]
		r.Offline = min(r.Offline+1, len(steps)-1)
		return d, d
	}
	r.Offline = 0
	if failure.After > 0 {
		return min(30*time.Second, failure.After), failure.After
	}
	steps := [...]time.Duration{1, 2, 4, 8, 16, 30}
	base := steps[min(max(0, r.Backoff), len(steps)-1)] * time.Second
	r.Backoff = min(r.Backoff+1, len(steps)-1)
	d := base * time.Duration(80+rand.IntN(21)) / 100
	return d, d
}

// Rebuild the request for the selected model before resending the pending turn.
// ErrRetryOnSelectedModel signals an explicit switch from a recovery card.
var ErrRetryOnSelectedModel = errors.New("retry on selected model")

func (a *Agent) awaitRequestChoice(ctx context.Context, r *session.RequestRetry) error {
	notice := r.CreditsNotice
	state := "has a question"
	parentNote := "gx: my last request failed and waits for the user (Out of credits). Only the user can continue it from their view, so tell them."
	if r.Cause == "sign_in" {
		parentNote = "gx: my last request failed and waits for the user (Sign-in expired). Only the user can continue it from their view, so tell them."
	} else if r.Cause == "daily_limit" {
		parentNote = "gx: my last request failed and waits for the user (Daily limit reached). Only the user can continue it from their view, so tell them."
	} else if r.AwaitFilterChoice {
		notice = "Blocked by the content filter · press Esc and rephrase"
		parentNote = "gx: my last request failed and waits for the user (Blocked by the content filter). Only the user can continue it from their view, so tell them."
	} else if r.AwaitShorterRequest {
		notice = "Still too long after compacting · press Esc and shorten your message"
		parentNote = "gx: my last request failed and waits for the user (Still too long after compacting). Only the user can continue it from their view, so tell them."
	} else if r.RejectedNotice != "" {
		notice = r.RejectedNotice
		parentNote = "gx: my last request failed and waits for the user (The provider rejected this request). Only the user can continue it from their view, so tell them."
		if r.ParentMayRetry() {
			state = "waiting"
			parentNote = "gx: my last request failed and waits for a follow-up (The provider rejected this request). A message from you sends it again."
		}
	}
	if a.ContinueAfterFailure == nil {
		if r.Cause == "daily_limit" || r.Cause == "sign_in" {
			return errors.New(notice)
		}
		if r.AwaitFilterChoice {
			return errors.New("gateway output blocked by content filter")
		}
		if r.AwaitShorterRequest {
			return model.ErrContextOverflow
		}
		if r.RejectedNotice != "" {
			return model.ErrRequestRejected
		}
		return model.ErrOutOfCredits
	}
	if a.parentAgent != nil {
		ctx = context.WithValue(ctx, questionSessionKey{}, a.Session.ID())
		resume := a.pauseRosterTurn(state)
		defer resume()
		// Recovery notices describe the wait, including for user-started child turns.
		// Only explicit messages to the parent carry the user's typed input.
		err := a.postParentFrame(ctx, map[string]any{
			"agent": a.agentName, "child_id": a.Session.ID(),
			"message": parentNote,
		})
		if err != nil && ctx.Err() == nil {
			a.Print("Could not notify the parent about the request wait: " + err.Error() + "\n")
		}
	}
	if (!r.AwaitFilterChoice || a.parentAgent != nil) && r.SignInProvider != "codex" && r.SignInProvider != "grok" {
		a.Print(notice + "\n")
	}
	for {
		err := a.ContinueAfterFailure(ctx, a.agentName, *r)
		if a.parentAgent == nil && errors.Is(err, ErrRetryOnSelectedModel) {
			if err := a.Session.ContinueOnModel(*r); err != nil {
				return err
			}
			return ErrRetryOnSelectedModel
		}
		var change *RecoveryPickerRequest
		if a.parentAgent == nil || !errors.As(err, &change) {
			if err != nil {
				return err
			}
			break
		}
		changed, err := a.selectChildModel(ctx, change.Query, r)
		if err != nil {
			return err
		}
		if !changed {
			continue
		}
		return ErrRetryOnSelectedModel
	}
	r.CreditsNotice, r.RejectedNotice = "", ""
	r.SignInProvider, r.SignInFingerprint, r.SignInRetryAt = "", "", 0
	r.AwaitShorterRequest = false
	if r.AwaitFilterChoice {
		r.FilterResends = 0
		r.AwaitFilterChoice = false
	}
	return a.Session.ContinueWithQueuedFeedback(*r)
}

// Select the model on the child writer so its profile and client agree before the next request.
func (a *Agent) selectChildModel(ctx context.Context, query string, r *session.RequestRetry) (bool, error) {
	c, ok := a.Provider.(*provider.Client)
	if !ok || a.PickChildModel == nil {
		return false, errors.New("model selection unavailable")
	}
	selected, err := a.chooseChildModel(ctx, c, query)
	if err != nil {
		if r != nil && ctx.Err() == nil {
			a.rootAgent().Print(err.Error() + "\n")
			return false, nil
		}
		return false, err
	}
	if selected.Model == "" {
		return false, nil
	}
	if err := ctx.Err(); err != nil {
		return false, err
	}
	oldModel := c.Model
	if err := a.applyChildModel(c, selected, r); err != nil {
		return false, err
	}
	a.announceChildModel(ctx, c, oldModel, a.Session.AgentProfile())
	return true, nil
}

func (a *Agent) chooseChildModel(ctx context.Context, c *provider.Client, query string) (model.TurnSelection, error) {
	catalog, err := c.PickerModels(ctx)
	if err != nil {
		when, _ := c.PickerRetry()
		if ctx.Err() != nil || query == "" && when.IsZero() {
			return model.TurnSelection{}, err
		}
	}
	// The picker previews the child's current preferences, which can
	// change while the failed request still holds its turn selection.
	current := c.TurnSelection(context.Background())
	return a.PickChildModel(ctx, a, c, a.agentName, query, current, catalog)
}

func (a *Agent) applyChildModel(c *provider.Client, selected model.TurnSelection, r *session.RequestRetry) error {
	var err error
	p := a.Session.AgentProfile()
	p.Model, p.Speed = selected.Model, selected.Speed()
	if selected.Effort != "" {
		p.Effort = selected.Effort
	}
	if r != nil {
		err = a.Session.ContinueChildOnModel(p, *r)
	} else {
		err = a.Session.SetAgentProfile(p)
	}
	if err != nil {
		return err
	}
	if err := a.Session.TrackLive(p.Model); err != nil {
		return err
	}
	c.Model = p.Model
	return nil
}

func (a *Agent) announceChildModel(ctx context.Context, c *provider.Client, oldModel string, p profile.AgentProfile) {
	effort := c.DisplayEffort(p.Model, p.Effort)
	if effort == "" {
		effort = "default"
	}
	a.rootAgent().Print(fmt.Sprintf("%s continues with %s (effort: %s, speed: %s)\n", a.agentName, p.Model, effort, p.Speed))
	if oldModel != p.Model && a.ObserveChildSwitch != nil {
		a.ObserveChildSwitch(ctx, a, oldModel, p.Model)
	}
}

// WithIdleChild runs a short read or update on the child's writer. When a
// parent owns the writer, its scheduler arbitrates with new delegations.
func (a *Agent) WithIdleChild(row session.LiveAgent, foreground bool, visit func(*Agent) error) error {
	return a.WithChildSettings(row, foreground, false, visit)
}

// WithChildSettings permits session-only updates on a running child. Its
// provider and other worker-owned fields must remain untouched until idle.
func (a *Agent) WithChildSettings(row session.LiveAgent, foreground, allowBusy bool, visit func(*Agent) error) error {
	path, ok := strings.CutPrefix(row.Address, a.Session.ID()+"/")
	if !ok || row.ID == "" {
		return errors.New("this child belongs to another session")
	}
	return a.withChildPath(path, row.ID, foreground, allowBusy, visit)
}

func (a *Agent) withChildPath(path, id string, foreground, allowBusy bool, visit func(*Agent) error) error {
	run := func() error {
		name, rest, nested := strings.Cut(path, "/")
		childID := a.Session.ChildID(name)
		if name == "" || childID == "" || !nested && childID != id {
			return errors.New("this child is no longer available")
		}
		var child *askChild
		var busy bool
		if foreground {
			h := a.children
			child = h.named[name]
			if child != nil {
				h.mu.Lock()
				busy = child.outstanding > 0
				h.mu.Unlock()
			}
		}
		if child == nil {
			if a.ChildProvider == nil {
				return errors.New("model selection unavailable")
			}
			var err error
			child, err = a.openProfiledChild(name, "")
			if err != nil {
				return err
			}
			defer child.close(false)
		}
		if nested {
			return child.agent.withChildPath(rest, id, busy, allowBusy, visit)
		}
		if busy && !allowBusy {
			return errors.New("This child is working. Change its model when the turn finishes.")
		}
		return visit(child.agent)
	}
	if foreground {
		return a.onInteractiveHost(run)
	}
	return run()
}

func (a *Agent) SelectListedChildModel(ctx context.Context, row session.LiveAgent, query string, access func(func(*Agent) error) error) error {
	var target *Agent
	var client *provider.Client
	var original model.TurnSelection
	err := access(func(child *Agent) error {
		p := child.Session.AgentProfile()
		c, _ := a.ChildProvider(child.Provider, p)
		var ok bool
		client, ok = c.(*provider.Client)
		if !ok || child.PickChildModel == nil {
			return errors.New("model selection unavailable")
		}
		target = child
		original = client.TurnSelection(ctx)
		return nil
	})
	if err != nil {
		return err
	}
	ctx = context.WithValue(ctx, questionSessionKey{}, row.ID)
	selected, err := target.chooseChildModel(ctx, client, query)
	if err != nil || selected.Model == "" {
		return err
	}
	var applied profile.AgentProfile
	err = access(func(child *Agent) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		c, ok := child.Provider.(*provider.Client)
		if !ok || c.TurnSelection(ctx) != original {
			return errors.New("The child's model settings changed. Select the model again.")
		}
		if err := child.applyChildModel(c, selected, nil); err != nil {
			return err
		}
		target = child
		applied = child.Session.AgentProfile()
		return nil
	})
	if err == nil {
		target.announceChildModel(ctx, client, original.Model, applied)
	}
	return err
}

var errMalformedCallLimit = errors.New("The model's tool call could not be read 3 times in a row (provider reason: MALFORMED_FUNCTION_CALL). Continue with a follow-up prompt if needed.")

func (a *Agent) malformedCallFeedback(ctx context.Context, count int, failure *provider.MalformedFunctionCall, tools []model.Tool) (string, error) {
	var name string
	for _, candidate := range failure.Names {
		if slices.ContainsFunc(tools, func(t model.Tool) bool { return t.Name == candidate }) {
			name = candidate
			break
		}
	}
	event := "malformed_tool_call_feedback"
	if count >= 3 {
		event = "malformed_tool_call_failed"
	}
	row := netdiag.NewCall(ctx, time.Now(), "gateway", false)
	trace := debugtrace.OpenContext(ctx, a.Profile)
	trace.Line("agent", "event=%s turn_id=%d step_id=%d count=%d tool=%s tool_call_count=%d", event, row.TurnID, row.StepID, count, name, failure.Count)
	trace.Close()
	if count >= 3 {
		return "", errMalformedCallLimit
	}
	const notice = "The model's tool call could not be read (provider reason: MALFORMED_FUNCTION_CALL). Asking it to try again."
	a.operationalNotice(notice)
	if name != "" {
		name = " to " + name
	}
	if count == 1 {
		return "Your last tool call" + name + " could not be read: the provider reported MALFORMED_FUNCTION_CALL, and gx did not run it. Call the tool again with arguments that are valid JSON and match its schema, or answer in text.", nil
	}
	return "Your tool call" + name + " could not be read again (MALFORMED_FUNCTION_CALL), and gx did not run it. Long or deeply nested arguments often cause this: make smaller calls with short arguments, such as writing a large file in several steps, or answer in text.", nil
}

type terminalRetryFailure struct {
	cause    error
	attempts int
}

func (e *terminalRetryFailure) Error() string {
	return fmt.Sprintf("%s · stopped after %d attempts", e.cause, e.attempts)
}

func (e *terminalRetryFailure) Unwrap() error { return e.cause }

// RestoreFailedPrompt reports whether the request ended without an active
// recovery choice. The caller owns the draft and decides if it is empty.
func RestoreFailedPrompt(err error) bool {
	var exhausted *terminalRetryFailure
	var stream *provider.GatewayStreamFailure
	return errors.As(err, &exhausted) || errors.As(err, &stream) && stream.ErrorFinish
}

func (a *Agent) requestWithRetry(ctx context.Context, afterOverflow bool, tools []model.Tool, send func(context.Context, requestAttempt) (model.Message, error)) (settled model.Message, requestErr error) {
	if a.UnexecutedTool != nil {
		// The provider may regenerate a call on a later attempt in this step.
		// Delay its terminal event until the accepted call IDs are known.
		type observation struct{ name, detail string }
		pending := map[string]observation{}
		var order []string
		ctx = model.WithProvisionalTool(ctx, func(id, name, detail string) {
			prev, ok := pending[id]
			if !ok {
				order = append(order, id)
			}
			if name == prev.name && detail == "" {
				detail = prev.detail
			}
			pending[id] = observation{name, detail}
		})
		defer func() {
			if ctx.Err() != nil {
				return
			}
			for _, call := range settled.Calls {
				// Only admitted calls receive session IDs. After a cutoff
				// that ID can belong to an earlier, skipped stream start.
				if call.ProvisionalID != "" {
					delete(pending, call.ProvisionalID)
				} else {
					delete(pending, call.ID)
				}
			}
			reason := "Connection interrupted before "
			if errors.Is(requestErr, model.ErrOutputLimit) {
				reason = "Cut off at the output limit before "
			}
			for i := len(order) - 1; i >= 0; i-- {
				id := order[i]
				if obs := pending[id]; obs.name != "" {
					if obs.detail == "" {
						obs.detail = "tool call"
					}
					a.UnexecutedTool(id, obs.name, reason+obs.detail+" ran")
				}
			}
		}()
	}
	r := a.Session.RequestRetry()
	if r.RegenerateLocalCall {
		// Older checkpoints recorded only interrupted local calls.
		r.ToolRecovery = model.RegenerateLocalTool
		r.RegenerateLocalCall = false
	}
	// ACP counts attempts since the editor resumed. The retry message and
	// saved request keep the cumulative attempt number across restarts.
	editor := a.HookSurface == "acp"
	offset := 0
	show := func(state, message string) {
		status := model.RetryStatus{State: state, Message: message, Attempt: r.Attempt - offset, Cause: r.Cause}
		if editor && state == "retrying" && status.Attempt == 1 {
			status.Cause = ""
		}
		if a.RetryStatus != nil {
			a.RetryStatus(status)
		} else if message != "" {
			a.Print(message + "\n")
		}
	}
	show("", "")
	afterOverflow = afterOverflow || r.AwaitShorterRequest
	if r.WaitingForChoice() {
		if err := a.awaitRequestChoice(ctx, &r); err != nil {
			return model.Message{}, err
		}
	}
	if r.Attempt > 0 {
		if editor {
			offset = r.Attempt
		}
		r.Attempt++
		show("retrying", fmt.Sprintf("Resuming the interrupted request · attempt %d", r.Attempt))
	} else {
		r.Attempt = 1
	}
	var suffix []model.Message
	var firstFailure time.Time
	loginNoticeShown := false
	automatic := false
	for {
		if err := ctx.Err(); err != nil {
			return model.Message{}, err
		}
		attemptCtx := ctx
		if r.Attempt > 1 {
			if err := a.Session.SaveRequestRetry(r, automatic); err != nil {
				return model.Message{}, err
			}
		}
		if r.NoFast {
			attemptCtx = model.WithoutFast(ctx)
		}
		if r.SubscriptionAccount != "" {
			attemptCtx = provider.WithSubscriptionAccount(attemptCtx, r.SubscriptionAccount)
		}
		if r.ToolRecovery != "" && !r.FeedbackPending {
			attemptCtx = model.WithToolRecovery(attemptCtx, r.ToolRecovery)
		}
		reply, err := send(attemptCtx, requestAttempt{number: r.Attempt, automatic: automatic, suffix: suffix})
		if ctx.Err() != nil {
			return model.Message{}, ctx.Err()
		}
		var route *provider.GatewayStreamFailure
		errors.As(err, &route)
		// An interrupted resend with no new tool observations leaves the
		// previous attempt's evidence in force, including after a restart.
		r.FeedbackPending = false
		if route != nil && route.ToolRecovery == "" {
			route.ToolRecovery = r.ToolRecovery
		}
		var failure *model.RetryFailure
		retryable := errors.As(err, &failure)
		if retryable && failure.Cause == "login_refused" {
			if a.ContinueAfterFailure == nil {
				return reply, failure.Err
			}
			if !loginNoticeShown && failure.Notice != "" && ctx.Err() == nil {
				a.Print(failure.Notice + "\n")
				loginNoticeShown = true
			}
		}
		if route != nil && route.Confirmed != nil {
			r.ToolRecovery = route.ToolRecovery
			if retryable {
				r.Cause = failure.Cause
			}
			m := model.Message{Role: "assistant", Gateway: route.Confirmed, StandaloneResponse: true}
			if err := a.Session.SaveRecoveryMessage(r, m); err != nil {
				return model.Message{}, err
			}
			evidence := m.RecoveredGatewayMessages()
			projectToolOutput(evidence, a.Workspace.MaxToolResultBytes)
			suffix = append(suffix, evidence...)
			trace := debugtrace.OpenContext(ctx, a.Profile)
			trace.Line("agent", "event=provider_tool_recovery_materialized tool_call_count=%d", len(m.Gateway.RecoveredIDs))
			trace.Close()
		}
		var malformed *provider.MalformedFunctionCall
		if errors.As(err, &malformed) {
			r.MalformedCalls++
			note, err := a.malformedCallFeedback(ctx, r.MalformedCalls, malformed, tools)
			if err != nil {
				return model.Message{}, err
			}
			if route != nil {
				r.ToolRecovery = route.ToolRecovery
			}
			r.FeedbackPending = true
			if err := a.Session.SaveRecoveryMessage(r, model.Message{Role: model.HookContextRole, Content: note}); err != nil {
				return model.Message{}, err
			}
			suffix = append(suffix, model.Message{Role: "user", Content: note})
			automatic = false
			continue
		}
		if !retryable {
			route.Trace(ctx, a.Profile, r.Attempt, false)
		}
		// A completed Gateway error returns the prompt to the root composer.
		// An interrupted stream or an HTTP rejection still offers recovery.
		rejected := errors.Is(err, model.ErrRequestRejected) && !(route != nil && route.ErrorFinish && a.parentAgent == nil)
		tooLong := afterOverflow && errors.Is(err, model.ErrContextOverflow)
		var signIn *provider.SignInExpired
		var daily *provider.GoogleDailyLimit
		if a.ContinueAfterFailure != nil && (errors.As(err, &signIn) || errors.As(err, &daily) || tooLong || rejected || errors.Is(err, model.ErrOutOfCredits)) {
			if signIn != nil {
				r.SubscriptionAccount = signIn.Account
				r.Cause, r.CreditsNotice = "sign_in", signIn.Error()
				r.SignInProvider, r.SignInFingerprint, r.SignInRetryAt = signIn.Provider, signIn.Fingerprint, time.Now().Add(3*time.Minute).UnixMilli()
			} else if daily != nil {
				r.Cause, r.CreditsNotice = "daily_limit", daily.Error()
				r.DailyLimitModel, r.OfferGeminiKey = daily.Model, daily.Plan
			} else if tooLong {
				r.Cause, r.AwaitShorterRequest = "too_long", true
			} else if rejected {
				r.Cause, r.RejectedNotice = "invalid_request", err.Error()
				var diagnostic interface{ RecoveryNotice() string }
				if errors.As(err, &diagnostic) {
					r.RejectedNotice = diagnostic.RecoveryNotice()
				}
			} else {
				r.Cause, r.CreditsNotice = "quota_exhausted", err.Error()
			}
			if err := a.Session.BeginRecoveryWait(&r, a.childWorkID); err != nil {
				return model.Message{}, err
			}
			if err := a.awaitRequestChoice(ctx, &r); err != nil {
				return model.Message{}, err
			}
			r.Attempt++
			automatic = false
			show("retrying", fmt.Sprintf("Retrying (try %d)", r.Attempt))
			continue
		}
		var review provider.ToolReviewRequired
		if errors.As(err, &review) {
			show("failed", review.Error())
			return reply, err
		}
		if !retryable {
			if r.Attempt > 1 {
				if err == nil || errors.Is(err, model.ErrOutputLimit) {
					show("recovered", "")
				} else {
					var decode provider.StreamDecodeError
					if errors.As(err, &decode) {
						err = &terminalRetryFailure{cause: err, attempts: r.Attempt}
					}
					show("failed", "")
				}
			}
			return reply, err
		}
		if route != nil && route.ToolRecovery != "" {
			r.ToolRecovery = route.ToolRecovery
		}
		if firstFailure.IsZero() {
			firstFailure = time.Now()
		}
		r.Cause = failure.Cause

		if r.Cause == "unreadable" {
			r.UnreadableReplies++
			if r.UnreadableReplies >= 3 {
				r.Cause = "dropped"
				route.Trace(ctx, a.Profile, r.Attempt, false)
				show("failed", fmt.Sprintf("⚠ Network interrupted · unreadable reply · stopped after %d attempts", r.Attempt))
				return reply, err
			}
		}
		if errors.Is(err, provider.ErrUnexpectedSocket) {
			r.UnexpectedErrors++
		}
		if r.UnexpectedErrors >= 3 {
			route.Trace(ctx, a.Profile, r.Attempt, false)
			show("failed", fmt.Sprintf("⚠ Network interrupted · OS error, see /trace · stopped after %d attempts", r.Attempt))
			return reply, err
		}
		if r.Cause == "server" {
			r.ServerStreak++
			if r.ServerStreak >= 3 && failure.Fast {
				r.NoFast = true
			}
		} else {
			r.ServerStreak = 0
		}
		if failure.Cause == "content_filter" {
			const limit = 3
			route.Trace(ctx, a.Profile, r.Attempt, r.FilterResends < limit)
			if r.FilterResends >= limit {
				if a.ContinueAfterFailure == nil {
					show("failed", failure.Label)
					return reply, err
				}
				r.AwaitFilterChoice = true
				if err := a.Session.BeginRecoveryWait(&r, a.childWorkID); err != nil {
					return model.Message{}, err
				}
				if err := a.awaitRequestChoice(ctx, &r); err != nil {
					return model.Message{}, err
				}
				automatic = false
				r.Attempt++
				show("retrying", fmt.Sprintf("Retrying (try %d)", r.Attempt))
			} else {
				r.FilterResends++
				if err := a.Session.SaveRequestRetry(r, false); err != nil {
					return model.Message{}, err
				}
				r.Attempt++
				automatic = true
				show("retrying", fmt.Sprintf("%s · retrying (%d/%d)", failure.Label, r.FilterResends, limit))
			}
			continue
		}
		if failure.Cause != "offline" {
			r.FilterResends = 0
		}
		delay, cost := retryDelay(&r, failure)
		withinBudget := a.RetryBudget <= 0 || cost <= a.RetryBudget-time.Since(firstFailure)
		route.Trace(ctx, a.Profile, r.Attempt, withinBudget)
		if !withinBudget {
			show("failed", failure.Label)
			return reply, err
		}
		if err := a.Session.SaveRequestRetry(r, false); err != nil {
			return model.Message{}, err
		}
		deadline := time.Now().Add(delay)
		for left := delay; left > 0; left = time.Until(deadline) {
			seconds := (left + time.Second - 1) / time.Second
			wait := fmt.Sprintf("%s · next try in %ds", failure.Label, seconds)
			if failure.Cause != "offline" {
				wait += fmt.Sprintf(" · attempt %d", r.Attempt)
			}
			show("waiting", wait)
			if editor && failure.Cause == "offline" {
				left = min(left, time.Second)
			}
			timer := time.NewTimer(left)
			select {
			case <-ctx.Done():
				timer.Stop()
				return model.Message{}, ctx.Err()
			case <-timer.C:
			}
		}
		r.Attempt++
		automatic = true
		verb := "retrying"
		if failure.Cause == "server" && r.NoFast {
			verb = "retrying without Fast"
		}
		show("retrying", fmt.Sprintf("%s · %s (try %d)", failure.Label, verb, r.Attempt))
	}
}
