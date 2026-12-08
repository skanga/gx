package googleauth

import (
	"encoding/base64"
	"encoding/json"
	"math"
	"strings"
	"testing"
)

func tokenResponse(t *testing.T, change func(token, claims map[string]any)) []byte {
	t.Helper()
	claims := map[string]any{"iss": "https://accounts.google.com", "aud": "client", "exp": 200, "nonce": "request", "sub": "account:123", "email": "user@example.test"}
	token := map[string]any{"scope": "openid  https://www.googleapis.com/auth/generative-language.peruserquota email", "token_type": "bearer", "expires_in": 60, "access_token": "secret-a", "refresh_token": "secret-r"}
	if change != nil {
		change(token, claims)
	}
	payload, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	if _, exists := token["id_token"]; !exists {
		token["id_token"] = "header." + base64.RawURLEncoding.EncodeToString(payload) + ".signature"
	}
	data, err := json.Marshal(token)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestInvalidCodeExchangeResponses(t *testing.T) {
	for _, tc := range []struct {
		claims bool
		field  string
		value  any
	}{
		{false, "scope", "email"}, {false, "token_type", "DPoP"}, {false, "access_token", ""}, {false, "refresh_token", ""}, {false, "expires_in", 0}, {false, "expires_in", int64(math.MaxInt64)}, {false, "refresh_token_expires_in", nil}, {false, "refresh_token_expires_in", 0}, {false, "id_token", "invalid"},
		{true, "iss", "example.test"}, {true, "aud", []string{"client"}}, {true, "exp", 65}, {true, "nonce", "other"}, {true, "sub", "a b"}, {true, "sub", strings.Repeat("a", 1025)}, {true, "email", ""},
	} {
		t.Run(tc.field, func(t *testing.T) {
			data := tokenResponse(t, func(token, claims map[string]any) {
				if tc.claims {
					claims[tc.field] = tc.value
				} else {
					token[tc.field] = tc.value
				}
			})
			a, err := parseAccount(data, "client", "request", 125)
			if err == nil || a != nil || strings.Contains(err.Error(), "secret-") {
				t.Fatal("invalid response produced credentials or unsafe error")
			}
		})
	}
}

func TestGoogleSessionLifetimes(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		data := tokenResponse(t, func(token, claims map[string]any) {
			claims["iss"] = "accounts.google.com"
			claims["exp"] = 66
			if explicit {
				token["refresh_token_expires_in"] = 77
			}
		})
		account, err := parseAccount(data, "client", "request", 125)
		if err != nil {
			t.Fatal(err)
		}
		ttl := int64(7 * 86400)
		if explicit {
			ttl = 77
		}
		if account.Subject != "account:123" || account.Email != "user@example.test" || account.ClientID != "client" || account.AccessToken != "secret-a" || account.RefreshToken != "secret-r" || account.AccessExpires != 185 || account.RefreshExpires != 125+ttl || len(account.Scopes) != 3 {
			t.Fatal("lost account metadata")
		}
	}
}
