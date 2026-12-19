package mcp

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"unicode/utf8"

	"gx/internal/model"
)

type loginToken struct {
	Access  string
	Refresh *string
	Expires *uint64
}

// Only the error fields and recognized token types may appear in a diagnostic.
func parseLoginToken(status int, body []byte, secrets ...string) (loginToken, string) {
	var fields map[string]json.RawMessage
	object := json.Unmarshal(body, &fields) == nil && fields != nil
	if !object {
		fields = nil
	}
	var token loginToken
	var kind, refresh string
	hasKind := jsonString(fields["token_type"], &kind)
	hasAccess := jsonString(fields["access_token"], &token.Access)
	bound := boundTokenType(kind)
	if status == http.StatusOK && hasKind && !bound && validAccessToken(token.Access) {
		if jsonString(fields["refresh_token"], &refresh) {
			token.Refresh = &refresh
		}
		var expires *uint64
		if json.Unmarshal(fields["expires_in"], &expires) == nil {
			token.Expires = expires
		}
		return token, ""
	}
	var code, description string

	jsonString(fields["error"], &code)
	code = strings.Trim(code, oauthSpace)
	if code != "" && strings.IndexFunc(code, func(r rune) bool { return r < 32 || r == 127 }) < 0 {
		jsonString(fields["error_description"], &description)
		description = strings.TrimRight(strings.TrimLeft(description, oauthSpace), oauthSpace+".")
		if description != "" {
			code += ": " + description
		}
		jsonString(fields["refresh_token"], &refresh)
		for _, secret := range append(secrets, token.Access, refresh) {
			if secret != "" {
				code = strings.ReplaceAll(code, secret, "[redacted]")
			}
		}
		return loginToken{}, model.RedactDiagnostic(code)
	}
	switch {
	case status != http.StatusOK:
		return loginToken{}, fmt.Sprintf("its token endpoint answered HTTP %d", status)
	case !object:
		return loginToken{}, "its token endpoint's answer isn't a JSON object"
	case fields["token_type"] == nil:
		return loginToken{}, "its token response has no token_type"
	case !hasKind:
		return loginToken{}, "its token_type isn't a string"
	case bound:
		return loginToken{}, fmt.Sprintf("its token is of type %s, which can't be sent as a Bearer token", kind)
	case !hasAccess && fields["access_token"] != nil:
		return loginToken{}, "its access_token isn't a string"
	case token.Access != "":
		return loginToken{}, "its token has characters OAuth doesn't allow"
	default:
		return loginToken{}, "its token response has no access_token"
	}
}

func boundTokenType(kind string) bool {
	switch strings.ToLower(kind) {
	case "dpop", "pop", "mac", "n_a":
		return true
	}
	return false
}

const oauthSpace = " \t\r\n\v\f"

// fx bounds the provider's words before escaping them for one terminal line.
func loginFailure(name, reason, detail string) error {
	detail = strings.TrimRight(strings.TrimLeft(detail, oauthSpace), oauthSpace+".")
	if len(detail) > 300 {
		end := 300
		for !utf8.RuneStart(detail[end]) {
			end--
		}
		detail = strings.TrimRight(detail[:end], oauthSpace+".")
	}
	if detail != "" {
		detail = strings.Map(func(r rune) rune {
			if r >= '\t' && r <= '\r' {
				return ' '
			}
			return r
		}, detail)
		reason += " (" + CommandDiagnostic(detail) + ")"
	}
	return fmt.Errorf("Couldn't sign in to %s: %s.", safeText(name), reason)
}
