package mcp

import (
	"crypto/sha256"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"gx/internal/model"
)

// Read one scheme or parameter at a time so quoted commas and parameters
// belonging to another scheme cannot change the Bearer challenge.
var challengeItem = regexp.MustCompile(`^([^=," \t\r\n]+)(?:[ \t]*=[ \t]*(?:"((?:[^"\\]|\\.)*)"|([^, \t\r\n]*)))?`)
var quotedPair = regexp.MustCompile(`\\(.)`)
var plainOAuthCode = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

func bearerParameters(headers http.Header) map[string]string {
	for _, line := range headers.Values("WWW-Authenticate") {
		var params map[string]string
		for {
			line = strings.TrimLeft(line, " ,\t\r\n")
			m := challengeItem.FindStringSubmatch(line)
			if m == nil {
				break
			}
			line = line[len(m[0]):]
			if !strings.Contains(m[0], "=") {
				if params != nil {
					break
				}
				if strings.EqualFold(m[1], "Bearer") {
					params = make(map[string]string)
				}
			} else if params != nil {
				name := strings.ToLower(m[1])
				switch name {
				case "resource_metadata", "scope", "error", "error_description":
					value := m[3]
					if value == "" {
						value = quotedPair.ReplaceAllString(m[2], "${1}")
					}
					params[name] = value
				}
			}
		}
		if params != nil {
			return params
		}
	}
	return nil
}

// grantChallenge identifies the saved credential used for the rejected request.
type grantChallenge struct {
	error
	credentialHash [sha256.Size]byte
}

func (c grantChallenge) Unwrap() error { return c.error }

type loginRefusal struct{ words string }

func (r loginRefusal) Error() string { return r.words }
func (r loginRefusal) Unwrap() error { return httpStatusError(http.StatusUnauthorized) }

func refusedLogin(name, which, access string, headers http.Header) loginRefusal {
	params := bearerParameters(headers)
	why := ""
	code := params["error"]
	if plainOAuthCode.MatchString(code) && (access == "" || !strings.Contains(code, access)) && model.RedactDiagnostic(code) == code {
		why = code
	}
	description := params["error_description"]
	if access != "" {
		description = strings.ReplaceAll(description, access, "[redacted]")
	}
	description = model.RedactDiagnostic(description)
	escape := strings.NewReplacer("\\", "\\\\", "\"", "\\\"")
	description = inline(escape.Replace(description), 240)
	if description != "" {
		if why != "" {
			why += ": "
		}
		why += "\"" + description + "\""
	}
	if why != "" {
		why = " (" + why + ")"
	}
	return loginRefusal{words: fmt.Sprintf("%s refused the %s login%s", inline(name, 160), which, why)}
}
