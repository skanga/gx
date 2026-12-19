package provider

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"gx/internal/debugtrace"
	"gx/internal/netdiag"

	"gx/internal/model"
)

// Higher ranks carry more information. Equally decisive events keep the first failure.
const (
	gatewayUncoded = iota + 1
	gatewayTransient
	gatewayTimedOut
	gatewayClassified
)

type gatewayFailure struct {
	rank   int
	err    error
	detail string
}

func (f *gatewayFailure) observe(next gatewayFailure) {
	if next.rank > f.rank {
		*f = next
	}
}

type gatewayObject map[string]json.RawMessage

func (o gatewayObject) object(key string) gatewayObject {
	var child gatewayObject
	_ = json.Unmarshal(o[key], &child)
	return child
}

func (o gatewayObject) str(key string) string {
	var value string
	_ = json.Unmarshal(o[key], &value)
	return value
}

func (o gatewayObject) code() string {
	if code := o.str("code"); code != "" {
		return code
	}
	switch kind := o.str("type"); kind {
	case "error", "AI_APICallError":
		return ""
	default:
		return kind
	}
}

// Use fields on the object that decided the failure class. SDK wrappers
// can carry their own message alongside a different inner failure.
func (o gatewayObject) diagnostic(code, credential string) string {
	detail := code
	if message := o.str("message"); message != "" {
		if detail == "" {
			detail = "provider_error"
		}
		detail += ": " + message
	} else {
		for _, field := range []string{"detail", "details", "reason"} {
			if message := o.str(field); message != "" {
				detail = "provider_error: " + message
				break
			}
		}
	}
	return safeGatewayDetail(strings.TrimSpace(detail), credential, 256)
}

// Return the provider's human-readable reason without including the response
// envelope, terminal controls, or the credential used for the request.
func gatewayRejectionReason(raw []byte, credential string) (reason string, restricted bool) {
	var root gatewayObject
	if json.Unmarshal(raw, &root) != nil {
		return "", false
	}
	e := root.object("error")
	param := e.object("param")
	restricted = e.code() == "RestrictedProvidersError" || e.code() == "no_providers_available" || param.str("name") == "RestrictedProvidersError"
	reason = e.str("message")
	if reason == "" {
		reason = param.str("message")
	}
	return safeGatewayDetail(reason, credential, 768), restricted
}

func safeGatewayDetail(detail, credential string, limit int) string {
	if credential != "" {
		detail = strings.ReplaceAll(detail, credential, "[redacted]")
	}
	return safeCallText(model.RedactDiagnostic(detail), limit)
}

type gatewayStreamRejection string

func (e gatewayStreamRejection) Error() string { return string(e) }
func (gatewayStreamRejection) Unwrap() error   { return model.ErrRequestRejected }
func (gatewayStreamRejection) FailureKind() string {
	return "invalid_request"
}

func namesOutOfCredits(raw []byte) bool {
	var root gatewayObject
	if json.Unmarshal(raw, &root) != nil {
		return false
	}
	code := root.object("error").code()
	return code == "credit_card_required" || code == "insufficient_quota"
}

func gatewayTimeout() gatewayFailure {
	return gatewayFailure{rank: gatewayTimedOut, err: &model.RetryFailure{Cause: "dropped", Label: "Connection lost", Err: errors.New("gateway stream timed out")}}
}

func gatewayFilterFailure() error {
	return &model.RetryFailure{Cause: "content_filter", Label: "Blocked by the content filter", Err: errors.New("gateway output blocked by content filter")}
}

func gatewayErrorEvent(data, credential string) gatewayFailure {
	var root gatewayObject
	_ = json.Unmarshal([]byte(data), &root)
	source, code := root.eventCode()
	detail := root.eventDetail(source, code, credential)
	failure := root.classifyEvent(data, source, code, detail)
	failure.detail = detail
	return failure
}

func (root gatewayObject) eventCode() (gatewayObject, string) {
	if code := root.str("code"); code != "" {
		return root, code
	}
	for _, field := range []string{"error", "providerError"} {
		wrapper := root.object(field)
		if code := wrapper.code(); code != "" {
			return wrapper, code
		}
		nested := wrapper.object("error")
		if code := nested.code(); code != "" {
			return nested, code
		}
	}
	return nil, ""
}

func (root gatewayObject) eventDetail(source gatewayObject, code, credential string) string {
	if code != "" {
		return source.diagnostic(code, credential)
	}
	if detail := root.diagnostic("", credential); detail != "" {
		return detail
	}
	for _, field := range []string{"error", "providerError"} {
		if text := root.str(field); text != "" {
			return safeGatewayDetail("provider_error: "+text, credential, 256)
		}
		wrapper := root.object(field)
		for _, obj := range []gatewayObject{wrapper.object("error"), wrapper, wrapper.object("param")} {
			kind := obj.str("type")
			if kind == "error" {
				kind = ""
			}
			if detail := obj.diagnostic(kind, credential); detail != "" {
				return detail
			}
		}
	}
	return ""
}

func (root gatewayObject) classifyEvent(data string, source gatewayObject, code, detail string) gatewayFailure {
	wrapper, provider := root.object("error"), root.object("providerError")
	if code == "invalid_request_error" && strings.Contains(source.str("message"), "Output blocked by content filtering policy") {
		blocked := true
		for _, obj := range []gatewayObject{root, source, source.object("param"), wrapper, wrapper.object("param"), provider, provider.object("param")} {
			if raw, ok := obj["statusCode"]; ok && string(raw) != "400" {
				blocked = false
				break
			}
		}
		if blocked {
			return gatewayFailure{rank: gatewayClassified, err: gatewayFilterFailure()}
		}
	}
	err := errors.New("gateway reported a stream error")
	switch code {
	case "gateway_stream_timeout":
		return gatewayTimeout()
	case "server_error", "internal_server_error", "api_error", "provider_error", "provider_down", "provider_unavailable", "no_available_providers", "service_unavailable", "bad_gateway", "overloaded", "overloaded_error", "timeout_error", "gateway_timeout", "gateway_stream_terminated":
		return gatewayFailure{rank: gatewayTransient, err: serverFailure(err)}
	case "rate_limit_exceeded", "rate_limit_error", "rate_limited", "too_many_requests":
		return gatewayFailure{rank: gatewayClassified, err: rateLimitFailure(err)}
	case "insufficient_quota":
		return gatewayFailure{rank: gatewayClassified, err: httpFailure{status: 429, quota: true, detail: "gateway quota exhausted"}}
	}
	if isContextOverflow(data) {
		return gatewayFailure{rank: gatewayClassified, err: model.ErrContextOverflow}
	}
	switch code {
	case "invalid_request_error", "invalid_prompt", "RestrictedProvidersError", "no_providers_available":
		return gatewayFailure{rank: gatewayClassified, err: gatewayStreamRejection(detail)}
	case "authentication_error", "permission_error", "model_not_found", "api_key_required", "credit_card_required":
		return gatewayFailure{rank: gatewayClassified, err: errors.New(detail)}
	}
	for _, obj := range []gatewayObject{root, wrapper, wrapper.object("param")} {
		var status int
		if json.Unmarshal(obj["statusCode"], &status) != nil || status < 100 || status > 599 {
			continue
		}
		switch {
		case status == 429:
			return gatewayFailure{rank: gatewayClassified, err: rateLimitFailure(httpFailure{status: status})}
		case status >= 500 && status != 501 && status != 505:
			return gatewayFailure{rank: gatewayTransient, err: serverFailure(httpFailure{status: status})}
		case status >= 400:
			return gatewayFailure{rank: gatewayClassified, err: httpFailure{status: status, detail: detail}}
		}
		break
	}
	if code != "" {
		return gatewayFailure{rank: gatewayClassified, err: errors.New(detail)}
	}
	return gatewayFailure{rank: gatewayUncoded, err: serverFailure(err)}
}

func (failure gatewayFailure) finish(data, reason string) error {
	if reason == "content-filter" {
		return gatewayFilterFailure()
	}
	var finish gatewayObject
	_ = json.Unmarshal([]byte(data), &finish)
	timeout := finish.str("code") == "gateway_stream_timeout" || finish.object("finishReason").str("raw") == "gateway_stream_timeout"
	for _, key := range []string{"error", "providerError"} {
		obj := finish.object(key)
		timeout = timeout || obj.str("code") == "gateway_stream_timeout" || obj.str("type") == "gateway_stream_timeout"
	}
	if reason == "error" {
		failure.observe(gatewayFailure{rank: gatewayUncoded, err: serverFailure(errors.New("gateway reported an error finish"))})
		if timeout {
			failure.observe(gatewayTimeout())
		}
		return failure.err
	}
	if timeout || failure.rank == gatewayTimedOut {
		return gatewayTimeout().err
	}
	return nil
}

// MalformedFunctionCall means the provider could not generate valid tool arguments.
type MalformedFunctionCall struct {
	Names []string
	Count int
}

func (*MalformedFunctionCall) Error() string { return "MALFORMED_FUNCTION_CALL" }

// ToolReviewRequired stops a retry when the provider attempted a tool with tools disabled.
type ToolReviewRequired string

func (e ToolReviewRequired) Error() string {
	return "⚠ Tool state needs review · " + string(e) + " · context preserved"
}

// GatewayStreamFailure carries observations from one HTTP 200 stream to the
// agent, which decides whether the same request will be sent again.
type GatewayStreamFailure struct {
	// ErrorFinish distinguishes an explicit error finish from a stream
	// that stopped after a diagnostic with no final disposition.
	ErrorFinish                          bool
	cause                                error
	selected, route, finish, detail      string
	fast, sawContent, sawTool, sawHosted bool
	Confirmed                            *model.GatewayReplay
	ToolRecovery                         model.ToolRecovery
}

func (f *GatewayStreamFailure) Error() string { return f.cause.Error() }
func (f *GatewayStreamFailure) Unwrap() error { return f.cause }

func (f *GatewayStreamFailure) Trace(ctx context.Context, profile string, attempt int, retry bool) {
	if f == nil {
		return
	}
	trace := debugtrace.OpenContext(ctx, profile)
	defer trace.Close()
	row := netdiag.NewCall(ctx, time.Now(), "gateway", false)
	if f.finish == "" {
		strategy := "stop"
		var failure *model.RetryFailure
		code := "StreamError"
		if errors.As(f, &failure) {
			switch f.ToolRecovery {
			case model.RegenerateLocalTool:
				strategy = "regenerate_tool"
			case model.ContinueConfirmedTool:
				strategy = "continue_after_confirmed_tool"
			case model.RepeatProviderSearch:
				strategy = "repeat_read_only_tool"
			case model.ReconcileProviderTool:
				strategy = "reconcile_tool"
			default:
				strategy = "retry_request"
			}
			switch failure.Cause {
			case "unreadable":
				code = "MalformedGatewaySseEvent"
			case "dropped":
				code = "ConnectionLost"
			}
		}
		var transport TransportError
		if errors.As(f, &transport) {
			code = transport.Code
		}
		trace.Line("gateway", "event=stream_error turn_id=%d step_id=%d err=%s cancel_requested=%t attempt=%d saw_content=%t saw_tool_start=%t saw_provider_tool_start=%t recovery=%s replay_safe=%t retry=%t", row.TurnID, row.StepID, code, ctx.Err() != nil, attempt, f.sawContent, f.sawTool, f.sawHosted, strategy, !f.sawContent && !f.sawTool, retry)
		return
	}
	trace.Line("agent", "event=route_failure turn_id=%d step_id=%d selected_model=%s route=%s fast_mode=%t attempt=%d http_status=200 finish_reason=%s saw_content=%t saw_tool_start=%t retry=%t detail=%s",
		row.TurnID, row.StepID, f.selected, f.route, f.fast, attempt, f.finish, f.sawContent, f.sawTool, retry, safeCallText(f.detail, 240))
	if retry && f.finish == "content-filter" {
		trace.Line("agent", "event=content_filter_resend turn_id=%d step_id=%d attempt=%d model=%s", row.TurnID, row.StepID, attempt+1, f.route)
	}
}

// Keep the original status and error classification when no retry is possible.
var errGatewayUpdatesRefused = httpFailure{status: 400, updatesRefused: true}

func refusesGatewayEffortUpdates(detail []byte) bool {
	var body gatewayObject
	if json.Unmarshal(detail, &body) != nil {
		return false
	}
	failure := body.object("error")
	return failure.str("type") == "AI_UnsupportedFunctionalityError" &&
		(failure.str("message") == "Configuration updates are only supported by GPT-6 and later models" ||
			failure.object("param").str("functionality") == "Message-level reasoningEffortUpdate")
}

// Gateway returns the last provider's status. An earlier size rejection
// still calls for a smaller request even if the final response is a 400.
func gatewayRejectedSize(body []byte) bool {
	if len(body) > 64<<10 || !json.Valid(body) {
		return false
	}
	var root object
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if dec.Decode(&root) != nil {
		return false
	}
	routing := root
	for _, key := range []string{"providerMetadata", "gateway", "routing"} {
		routing, _ = routing[key].(object)
	}
	models, _ := routing["modelAttempts"].([]any)
	for _, m := range models {
		attempt, _ := m.(object)
		providers, _ := attempt["providerAttempts"].([]any)
		for _, p := range providers {
			provider, _ := p.(object)
			if provider["statusCode"] == json.Number("413") {
				return true
			}
		}
	}
	return false
}
