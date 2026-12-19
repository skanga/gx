package gateway

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"

	"gx/internal/model"
)

// HTTPDiagnostic formats account and model errors for both the CLI and
// saved recovery notices. Only an explicit 403 can invalidate a team's pass.
func HTTPDiagnostic(status int, raw []byte, credential string) (detail string, noPass bool) {
	return httpDiagnostic(status, raw, []string{credential}, false)
}

var traceURL = regexp.MustCompile(`(?i)https?://[^\s<>"']+`)

// TraceDiagnostic keeps the provider's reason separate from the failure class.
// Decode before masking and clip last, even when the key contains JSON escapes.
func TraceDiagnostic(status int, raw []byte, secrets ...string) string {
	if len(raw) == 0 {
		return ""
	}
	secrets = slices.Clone(secrets)
	slices.SortFunc(secrets, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	detail, _ := httpDiagnostic(status, raw, secrets, true)
	return detail
}

func httpDiagnostic(status int, raw []byte, secrets []string, trace bool) (detail string, noPass bool) {
	limit := 1024
	if trace {
		limit = 200
	}
	mask := func(s string) string {
		for _, secret := range secrets {
			if secret != "" {
				s = strings.ReplaceAll(s, secret, "[redacted]")
			}
		}
		if trace {
			s = traceURL.ReplaceAllString(s, "[url]")
		}
		return model.RedactDiagnostic(s)
	}
	var envelope map[string]json.RawMessage
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &envelope) != nil || json.Unmarshal(envelope["error"], &fields) != nil || fields == nil {
		detail = fmt.Sprintf("HTTP %d", status)
		// Don't echo an unrecognized JSON envelope or a truncated object.
		if text := strings.TrimSpace(string(raw)); text != "" && !strings.HasPrefix(text, "{") && !strings.HasPrefix(text, "[") && !json.Valid(raw) {
			detail += ": " + mask(text)
		}
		return model.SafeCallText(detail, limit), false
	}
	var param map[string]json.RawMessage
	_ = json.Unmarshal(fields["param"], &param)
	str := func(value json.RawMessage) string {
		var s string
		_ = json.Unmarshal(value, &s)
		return s
	}
	code := cmp.Or(str(fields["code"]), str(fields["type"]), str(param["name"]))
	msg := mask(cmp.Or(str(fields["message"]), str(param["message"])))
	provider := str(fields["provider"])
	if provider == "" {
		// Redact before splitting so a dotted credential cannot leak a prefix.
		if _, tail, ok := strings.Cut(msg, "Providers considered: "); ok {
			provider = strings.TrimLeft(tail, " \t")
			if end := strings.IndexAny(provider, ".\n\r\t"); end >= 0 {
				provider = provider[:end]
			}
		}
	}
	title := "API request failed"
	if status == http.StatusUnauthorized || status == http.StatusForbidden {
		title = "API access denied"
	}
	detail = fmt.Sprintf("HTTP %d", status)
	if !trace {
		detail = title + " · " + detail
	}
	if provider != "" {
		detail += " · Provider: " + mask(provider)
	}
	if code != "" {
		detail += " · " + mask(code)
	}
	if msg != "" && msg != code {
		if code != "" {
			detail += ": "
		} else {
			detail += " · "
		}
		detail += msg
	}
	if !trace && status == http.StatusForbidden {
		lower := strings.ToLower(msg)
		switch {
		case strings.Contains(lower, "token pass credits are used up"):
			detail += " · This API key spends only Token Pass credit and cannot fall back to AI Gateway credits. Wait for the next billing period, use a standard API key, or run gx login."
		case strings.Contains(lower, "scoped to vercel token pass"):
			detail += " · Choose a Token Pass model in /model at standard speed, or use a standard AI Gateway key."
		case strings.Contains(lower, "requires an active vercel token pass"):
			detail += " · Check the team's Token Pass subscription at https://vercel.com/d?to=%2F%5Bteam%5D%2F%7E%2Fai-gateway%2Ftoken-pass or switch to a team with an active pass using gx teams or /login."
			noPass = true
		}
	}
	return model.SafeCallText(detail, limit), noPass
}
