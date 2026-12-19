package provider

import (
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"gx/internal/jsonwire"
	"gx/internal/model"
)

type googleErrorDetail struct {
	Message string
	Details []struct {
		Type               string `json:"@type"`
		Reason, RetryDelay string
		Violations         []struct {
			QuotaID    string
			QuotaValue json.RawMessage
		}
	}
}

type classifiedGoogleFailure struct {
	httpFailure
	kind string
}

func (f classifiedGoogleFailure) FailureKind() string { return f.kind }

func googleResponseFailure(resp *http.Response, raw []byte, name, key string, plan bool) error {
	var envelope struct{ Error googleErrorDetail }
	// Ignore the entire body on a parse failure, including raw retry hints.
	if len(raw) > 8<<10 || jsonwire.ExceedsDepth(raw, 32) || json.Unmarshal(raw, &envelope) != nil {
		envelope.Error = googleErrorDetail{}
		raw = nil
	}
	detail := envelope.Error
	message := strings.ToLower(detail.Message)
	var reason string
	for _, item := range detail.Details {
		if item.Type == "type.googleapis.com/google.rpc.ErrorInfo" {
			reason = item.Reason
			break
		}
	}
	status := resp.StatusCode
	failure := httpFailure{status: status}
	invalidKey := reason == "API_KEY_INVALID" || strings.Contains(message, "api key not valid")
	if plan && (status == 400 && invalidKey || status >= 401 && status <= 403) {
		return googlePlanRefusal(status, reason, detail.Message, key)
	}
	switch status {
	case 400:
		rawMessage := strings.ToLower(string(raw))
		switch {
		case invalidKey:
			failure.detail = "Google refused this Gemini API key. Paste a valid key: gx login google --api-key."
			return classifiedGoogleFailure{failure, "forbidden"}
		case strings.Contains(message, "location is not supported"), strings.Contains(message, "not available in your current location"):
			failure.detail = "Gemini API is not available in your current location."
		case strings.Contains(message, "stored interactions"), strings.Contains(message, "previous_interaction_id"):
			failure.detail = "Gemini rejected stored interaction state; stateless mode is required."
		case strings.Contains(message, "not supported for per-user quota"):
			failure.detail = "This Gemini model is unavailable on this route. Switch to a supported Gemini model."
		case isContextOverflow(string(raw)):
			return model.ErrContextOverflow
		case strings.Contains(rawMessage, "request_too_large"), strings.Contains(rawMessage, "payload_too_large"), strings.Contains(message, "request body too large"):
			return errRequestTooLarge
		}
	case 401, 402, 403:
		if status == 403 && reason == "SERVICE_DISABLED" {
			failure.detail = "Generative Language API is disabled for this Google project."
			break
		}
		failure.detail = fmt.Sprintf("Google refused this Gemini API key (HTTP %d).", status)
		text := strings.TrimSpace(detail.Message)
		if key != "" {
			text = strings.ReplaceAll(text, key, "[redacted]")
		}
		if text != "" && !strings.Contains(text, `\u`) {
			failure.detail += " " + safeCallText(model.RedactDiagnostic(text), 256)
		}
		if status == 402 {
			return classifiedGoogleFailure{failure, "forbidden"}
		}
	case 404:
		failure.detail = "Gemini endpoint or project is not allowlisted (HTTP 404)."
	case 413:
		return errRequestTooLarge
	case 429:
		return googleRateLimit(detail, name, resp.Header.Get("Retry-After"), plan)
	}
	if status >= 500 && status < 600 {
		failure.detail = fmt.Sprintf("Gemini service error (HTTP %d); please retry.", status)
		if retry, ok := responseFailure(resp, false).(*model.RetryFailure); ok {
			retry.Err = failure
			return retry
		}
	}
	if failure.detail == "" {
		failure.detail = fmt.Sprintf("Gemini request failed (HTTP %d).", status)
	}
	return failure
}

func googlePlanRefusal(status int, reason, message, token string) error {
	failure := httpFailure{status: status}
	lower := strings.ToLower(message)
	switch {
	case status == 401:
		failure.detail = "Google authentication failed. Sign in with Google again."
		return classifiedGoogleFailure{failure, "unauthorized"}
	case status == 403 && (reason == "ACCESS_TOKEN_SCOPE_INSUFFICIENT" || strings.Contains(lower, "insufficient authentication scopes")):
		failure.detail = "Sign in with Google again."
	case status == 403 && reason == "SERVICE_DISABLED":
		failure.detail = "Generative Language API is disabled for this Google project."
	case status == 403 && strings.Contains(lower, "oauth client is not authorized"):
		failure.detail = "Google has turned off sign-in for gx. Use a Gemini API key, or update gx."
	case status == 403 && strings.Contains(lower, "serviceusage.services.use"):
		failure.detail = "Google is still setting up your plan for gx. Try again in a few minutes."
	default:
		link := "https://one.google.com/settings?expand=upgrade&g1_last_touchpoint=64&g1_landing_page=75&utm_source=ai_studio&utm_campaign=ais_gemini_api_upsell&utm_medium=web"
		if i := strings.Index(message, "https://one.google.com/"); i >= 0 {
			candidate := strings.TrimRight(strings.Fields(message[i:])[0], ".,);]")
			if (token == "" || !strings.Contains(candidate, token)) && safeCallText(model.RedactDiagnostic(candidate), len(candidate)) == candidate {
				link = candidate
			}
		}
		failure.detail = "Your Google account needs an active Google AI Ultra subscription to use your plan in gx. Upgrade to Google AI Ultra: " + link + ". Or use a Gemini API key: gx login google --api-key."
	}
	return classifiedGoogleFailure{failure, "forbidden"}
}

var googlePlanLimit = regexp.MustCompile("(?i)reached today's .*? limit")
var googleDailyRate = regexp.MustCompile(`(?i)rate limit exceeded(?: for model \S+)? \(limit: ([0-9]+) (?:tokens|requests) per day\)`)

var googleRetrySeconds = regexp.MustCompile(`^([0-9]+)(?:\.([0-9]+))?s$`)
var googleHeaderSeconds = regexp.MustCompile(`^[0-9]+$`)

// Protobuf RetryInfo durations round up to the next second. Saturate at fx's
// unsigned 32-bit wait limit before converting the delay into a Go duration.
func geminiWaitSeconds(digits string) uint64 {
	seconds, _ := strconv.ParseUint(digits, 10, 32)
	return seconds
}

// GoogleDailyLimit identifies a daily quota separately from a transient rate limit.
type GoogleDailyLimit struct {
	httpFailure
	Model string
	Plan  bool
}

func googleRateLimit(detail googleErrorDetail, name, header string, plan bool) error {
	var wait uint64
	headerOK := googleHeaderSeconds.MatchString(strings.TrimSpace(header))
	if headerOK {
		wait = geminiWaitSeconds(strings.TrimSpace(header))
	}
	retrySeconds := wait
	hasWait := headerOK
	rate := googleDailyRate.FindStringSubmatch(detail.Message)
	daily := googlePlanLimit.MatchString(detail.Message) || rate != nil
	unavailable := rate != nil && strings.Trim(rate[1], "0") == ""
	for _, d := range detail.Details {
		switch d.Type {
		case "type.googleapis.com/google.rpc.QuotaFailure":
			for _, v := range d.Violations {
				if strings.Contains(v.QuotaID, "PerDay") {
					daily = true
					value := strings.Trim(string(v.QuotaValue), `"`)
					unavailable = unavailable || value == "null" || strings.Trim(value, "0") == ""
				}
			}
		case "type.googleapis.com/google.rpc.RetryInfo":
			if delay := googleRetrySeconds.FindStringSubmatch(d.RetryDelay); delay != nil {
				wait = geminiWaitSeconds(delay[1])
				if strings.Trim(delay[2], "0") != "" && wait < math.MaxUint32 {
					wait++
				}
				hasWait = true
				if !headerOK {
					retrySeconds = wait
				}
			}
		}
	}
	if unavailable {
		return classifiedGoogleFailure{httpFailure{status: 429, detail: "Gemini model " + name + " is unavailable on this route. Switch to a supported Gemini model."}, "invalid_request"}
	}
	if !daily {
		if !hasWait {
			wait = 15
			retrySeconds = wait
		}
		failure := rateLimitFailure(httpFailure{status: 429, detail: fmt.Sprintf("Rate limited by Gemini; retry in %d s.", wait)})
		failure.After = time.Duration(retrySeconds) * time.Second
		return failure
	}
	notice := "Daily limit reached for " + name
	if hasWait {
		hours, minutes := wait/3600, wait%3600/60
		var parts []string
		if hours > 0 {
			parts = append(parts, fmt.Sprintf("%d h", hours))
		}
		if minutes > 0 {
			parts = append(parts, fmt.Sprintf("%d min", minutes))
		}
		if len(parts) == 0 {
			parts = append(parts, "under a minute")
		}
		notice += "; resets in " + strings.Join(parts, " ")
	}
	notice += ". Switch models or try again after reset."
	if plan {
		notice += " Or use a Gemini API key: gx login google --api-key."
	}
	return &GoogleDailyLimit{httpFailure: httpFailure{status: 429, quota: true, detail: notice}, Model: name, Plan: plan}
}
