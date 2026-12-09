package provider

import (
	"encoding/json"
	"errors"
	"strings"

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
	rank int
	err  error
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
	return gatewayFailure{gatewayTimedOut, &model.RetryFailure{Cause: "gateway_stream_timeout", Label: "Gateway stream timed out", Err: errors.New("gateway stream timed out")}}
}

func gatewayFilterFailure() error {
	return &model.RetryFailure{Cause: "content_filter", Label: "Blocked by the content filter", Err: errors.New("gateway output blocked by content filter")}
}

func gatewayErrorEvent(data, credential string) gatewayFailure {
	var root gatewayObject
	_ = json.Unmarshal([]byte(data), &root)
	code := root.str("code")
	source := root
	wrapper := root.object("error")
	provider := root.object("providerError")
	for _, obj := range []gatewayObject{wrapper, provider} {
		if code != "" {
			break
		}
		source = obj
		code = source.code()
		if code == "" {
			source = obj.object("error")
			code = source.code()
		}
	}
	if code == "invalid_request_error" && strings.Contains(source.str("message"), "Output blocked by content filtering policy") {
		blocked := true
		for _, obj := range []gatewayObject{root, source, source.object("param"), wrapper, wrapper.object("param"), provider, provider.object("param")} {
			if raw, ok := obj["statusCode"]; ok && string(raw) != "400" {
				blocked = false
				break
			}
		}
		if blocked {
			return gatewayFailure{gatewayClassified, gatewayFilterFailure()}
		}
	}
	err := errors.New("gateway reported a stream error")
	switch code {
	case "gateway_stream_timeout":
		return gatewayTimeout()
	case "server_error", "internal_server_error", "api_error", "provider_error", "provider_down", "provider_unavailable", "no_available_providers", "service_unavailable", "bad_gateway", "overloaded", "overloaded_error", "timeout_error", "gateway_timeout", "gateway_stream_terminated":
		return gatewayFailure{gatewayTransient, serverFailure(err)}
	case "rate_limit_exceeded", "rate_limit_error", "rate_limited", "too_many_requests":
		return gatewayFailure{gatewayClassified, rateLimitFailure(err)}
	case "insufficient_quota":
		return gatewayFailure{gatewayClassified, httpFailure{status: 429, quota: true, detail: "gateway quota exhausted"}}
	}
	if isContextOverflow(data) {
		return gatewayFailure{gatewayClassified, model.ErrContextOverflow}
	}
	switch code {
	case "invalid_request_error", "invalid_prompt", "RestrictedProvidersError", "no_providers_available":
		return gatewayFailure{gatewayClassified, gatewayStreamRejection(source.diagnostic(code, credential))}
	case "authentication_error", "permission_error", "model_not_found", "api_key_required", "credit_card_required":
		return gatewayFailure{gatewayClassified, errors.New(source.diagnostic(code, credential))}
	}
	for _, obj := range []gatewayObject{root, wrapper, wrapper.object("param")} {
		var status int
		if json.Unmarshal(obj["statusCode"], &status) != nil || status < 100 || status > 599 {
			continue
		}
		switch {
		case status == 429:
			return gatewayFailure{gatewayClassified, rateLimitFailure(httpFailure{status: status})}
		case status >= 500 && status != 501 && status != 505:
			return gatewayFailure{gatewayTransient, serverFailure(httpFailure{status: status})}
		case status >= 400:
			detail := source.diagnostic(code, credential)
			if detail == "" {
				for _, candidate := range []gatewayObject{root, wrapper, wrapper.object("param"), provider} {
					kind := candidate.str("type")
					if kind == "error" {
						kind = ""
					}
					if detail = candidate.diagnostic(kind, credential); detail != "" {
						break
					}
				}
			}
			return gatewayFailure{gatewayClassified, httpFailure{status: status, detail: detail}}
		}
		break
	}
	if code != "" {
		return gatewayFailure{gatewayClassified, errors.New(source.diagnostic(code, credential))}
	}
	return gatewayFailure{gatewayUncoded, serverFailure(err)}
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
		failure.observe(gatewayFailure{gatewayUncoded, serverFailure(errors.New("gateway reported an error finish"))})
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
