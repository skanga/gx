package googleauth

import (
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"math/big"
	"strconv"
	"strings"
	"unicode/utf8"
)

const requiredScope = "https://www.googleapis.com/auth/generative-language.peruserquota"

type account struct {
	Subject        string   `json:"subject"`
	Email          string   `json:"email"`
	ClientID       string   `json:"client_id"`
	AccessToken    string   `json:"access_token"`
	RefreshToken   string   `json:"refresh_token"`
	AccessExpires  int64    `json:"access_token_expires_at_s"`
	RefreshExpires int64    `json:"refresh_token_expires_at_s"`
	Scopes         []string `json:"granted_scopes"`
	PrivateKey     string   `json:"dpop_private_key"`
	DPoPNonce      string   `json:"dpop_nonce,omitempty"`
}

// The fx record decoder accepts integer seconds as a number or a quoted
// number, including an integral decimal or exponent. A missing expiry and
// an explicit zero have different meanings.
type savedSeconds int64

func (s *savedSeconds) UnmarshalJSON(data []byte) error {
	value := string(data)
	if len(data) != 0 && data[0] == '"' {
		if err := json.Unmarshal(data, &value); err != nil {
			return ErrDamagedSession
		}
	}
	for i := 0; i < len(value); i++ {
		if value[i] == '_' && (i == 0 || i+1 == len(value) || value[i-1] < '0' || value[i-1] > '9' || value[i+1] < '0' || value[i+1] > '9') {
			return ErrDamagedSession
		}
	}
	value = strings.ReplaceAll(value, "_", "")
	if !strings.ContainsAny(value, ".eE") {
		n, err := strconv.ParseInt(value, 10, 64)
		if err != nil {
			return ErrDamagedSession
		}
		*s = savedSeconds(n)
		return nil
	}
	f, _, err := big.ParseFloat(value, 10, 113, big.ToNearestEven)
	if err != nil {
		return ErrDamagedSession
	}
	n, accuracy := f.Int64()
	if accuracy != big.Exact {
		return ErrDamagedSession
	}
	*s = savedSeconds(n)
	return nil
}

func (a *account) UnmarshalJSON(data []byte) error {
	type plainAccount account
	var decoded struct {
		plainAccount
		Access  *savedSeconds `json:"access_token_expires_at_s"`
		Refresh *savedSeconds `json:"refresh_token_expires_at_s"`
		Nonce   *string       `json:"dpop_nonce"`
	}
	if err := json.Unmarshal(data, &decoded); err != nil || decoded.Access == nil || decoded.Refresh == nil {
		return ErrDamagedSession
	}
	*a = account(decoded.plainAccount)
	a.AccessExpires = int64(*decoded.Access)
	a.RefreshExpires = int64(*decoded.Refresh)
	if decoded.Nonce != nil {
		if !validStoredText(*decoded.Nonce) {
			return ErrDamagedSession
		}
		a.DPoPNonce = *decoded.Nonce
	}
	return nil
}

var errInvalidResponse = errors.New("invalid Google token response")
var errScopeMissing = errors.New("Google did not grant permission to run Gemini models on your Google AI Ultra plan")
var errInvalidIdentity = errors.New("invalid Google ID token")

func textField(fields map[string]json.RawMessage, name string) string {
	var value string
	if json.Unmarshal(fields[name], &value) != nil {
		return ""
	}
	return value
}

func expiresAt(raw json.RawMessage, now int64) (int64, error) {
	var ttl int64
	if json.Unmarshal(raw, &ttl) != nil || ttl <= 0 || now > math.MaxInt64-ttl {
		return 0, errInvalidResponse
	}
	return now + ttl, nil
}

// Only call for the direct response to gx's code exchange at Google's token
// endpoint. The browser supplies the code, never the ID token or claims.
func parseAccount(body []byte, clientID, nonce string, now int64) (*account, error) {
	var token map[string]json.RawMessage
	if !utf8.Valid(body) || json.Unmarshal(body, &token) != nil || !strings.EqualFold(textField(token, "token_type"), "bearer") {
		return nil, errInvalidResponse
	}
	permitted := false
	var scopes []string
	for _, scope := range strings.Split(textField(token, "scope"), " ") {
		if scope == "" {
			continue
		}
		if scope == requiredScope {
			permitted = true
		}
		if len(scopes) < 32 {
			scopes = append(scopes, scope)
		}
	}
	if !permitted {
		return nil, errScopeMissing
	}
	parts := strings.Split(textField(token, "id_token"), ".")
	if len(parts) != 3 {
		return nil, errInvalidIdentity
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return nil, errInvalidIdentity
	}
	defer clear(payload)
	var claims map[string]json.RawMessage
	if !utf8.Valid(payload) || json.Unmarshal(payload, &claims) != nil {
		return nil, errInvalidIdentity
	}
	issuer := textField(claims, "iss")
	if issuer != "accounts.google.com" && issuer != "https://accounts.google.com" {
		return nil, errInvalidIdentity
	}
	if clientID == "" || textField(claims, "aud") != clientID || nonce == "" || subtle.ConstantTimeCompare([]byte(textField(claims, "nonce")), []byte(nonce)) != 1 {
		return nil, errInvalidIdentity
	}
	var expires *int64
	if json.Unmarshal(claims["exp"], &expires) != nil || expires == nil || (*expires <= math.MaxInt64-60 && *expires+60 <= now) {
		return nil, errInvalidIdentity
	}
	subject, email := textField(claims, "sub"), textField(claims, "email")
	if subject == "" || len(subject) > 1024 || strings.IndexFunc(subject, func(r rune) bool { return r < '!' || r > '~' }) >= 0 || email == "" {
		return nil, errInvalidIdentity
	}
	access, refresh := textField(token, "access_token"), textField(token, "refresh_token")
	if access == "" {
		return nil, errInvalidResponse
	}
	if refresh == "" {
		return nil, errors.New("Google did not issue a refresh token")
	}
	accessExpires, err := expiresAt(token["expires_in"], now)
	if err != nil {
		return nil, err
	}
	refreshTTL, ok := token["refresh_token_expires_in"]
	if !ok {
		refreshTTL = json.RawMessage("604800")
	}
	refreshExpires, err := expiresAt(refreshTTL, now)
	if err != nil {
		return nil, err
	}
	return &account{ClientID: clientID, Subject: subject, Email: email, AccessToken: access, RefreshToken: refresh, AccessExpires: accessExpires, RefreshExpires: refreshExpires, Scopes: scopes}, nil
}
