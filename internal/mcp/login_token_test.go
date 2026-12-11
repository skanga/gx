package mcp

import (
	"strings"
	"testing"
)

func TestLoginTokenFailure(t *testing.T) {
	kept := strings.Repeat("a", 284)
	for _, test := range []struct {
		status     int
		body, want string
	}{
		{400, `{"error":" invalid_\u0067rant  ","error_description":"expired\u000b."}`, "invalid_grant: expired"},
		{400, `{"error":"invalid_grant","error_description":" \r\n.\u000c"}`, "invalid_grant"},
		{400, `{"error":"invalid_grant","error_description":"bad\u001b[31m and \u007f and \u0007"}`, `invalid_grant: bad\x1b[31m and \x7f and \x07`},
		{400, `{"error":"bad\u001b[31mcode"}`, "its token endpoint answered HTTP 400"},
		{400, `{"error":"   ","error_description":"ignored"}`, "its token endpoint answered HTTP 400"},
		{400, `{"error":"invalid_grant","error_description":"` + kept + ` more more"}`, "invalid_grant: " + kept},
		{400, `{"error":"invalid_grant","error_description":"` + kept + `€"}`, "invalid_grant: " + kept},
		{502, "<html>private</html>", "its token endpoint answered HTTP 502"},
		{200, `{"error":"invalid_grant","error_description":"expired"}`, "invalid_grant: expired"},
		{200, `{"error":"denied","error_description":"echo known-code private-access private-refresh","access_token":"private-access","refresh_token":"private-refresh"}`, "denied: echo [redacted] [redacted] [redacted]"},
		{200, "null", "its token endpoint's answer isn't a JSON object"},
		{200, `{"access_token":"private"}`, "its token response has no token_type"},
		{200, `{"token_type":null}`, "its token_type isn't a string"},
		{200, `{"token_type":"dPoP","access_token":"private"}`, "its token is of type dPoP, which can't be sent as a Bearer token"},
		{200, `{"token_type":"Bearer","access_token":17}`, "its access_token isn't a string"},
		{200, `{"token_type":"Bearer","access_token":"bad\rheader"}`, "its token has characters OAuth doesn't allow"},
		{200, `{"token_type":"Bearer"}`, "its token response has no access_token"},
	} {
		token, why := parseLoginToken(test.status, []byte(test.body), "known-code")
		got := loginFailure("docs", "rejected", why).Error()
		if got != "Couldn't sign in to docs: rejected ("+test.want+")." || token.Access != "" {
			t.Errorf("status %d body %q: got %q, want %q", test.status, test.body, got, test.want)
		}
	}
}

func TestLoginTokenOptionalFields(t *testing.T) {
	token, why := parseLoginToken(200, []byte(`{"access_token":"usable","token_type":"user","refresh_token":false,"expires_in":"unknown"}`))
	if why != "" || token.Access != "usable" || token.Refresh != nil || token.Expires != nil {
		t.Fatalf("unexpected token or failure: %+v %q", token, why)
	}
}

func TestAuthorizationPageFailure(t *testing.T) {
	for _, test := range []struct{ query, want string }{
		{"error=access_denied&error_description=%20%09.", " (access_denied)"},
		{"error=access_denied&error_description=User++declined.", " (User  declined)"},
		{"error=%0Baccess_denied", " (access_denied)"},
		{"error=%0B", ""},
		{"error=access_denied&error_description=" + strings.Repeat("a", 299) + "+more", " (" + strings.Repeat("a", 299) + ")"},
	} {
		answer, valid := parseLoginCallback("state=test&"+test.query, "test", issuerMetadata{})
		if !valid || answer.code != "" {
			t.Fatalf("invalid refusal: %q", test.query)
		}
		if got := loginFailure("docs", "the sign-in page returned an error", answer.failure).Error(); got != "Couldn't sign in to docs: the sign-in page returned an error"+test.want+"." {
			t.Errorf("query %q: %q", test.query, got)
		}
	}
}
