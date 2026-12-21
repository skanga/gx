package workspace

import (
	"context"
	"gx/internal/model"
	"testing"
)

func TestWebSearchAdmission(t *testing.T) {
	const unavailable = "web_search is unavailable: no local runtime with a configured Gateway transport policy is installed"
	cases := []struct{ raw, want string }{
		{"{", "web_search arguments must be valid JSON"},
		{"null", "web_search arguments must be an object"},
		{"{}", "web_search field \"query\" is required"},
		{`{"query":null}`, `web_search field "query" must be a string`},
		{`{"query":"🍋"}`, `web_search field "query" must contain at least two characters`},
		{`{"query":"\ud800a"}`, "web_search arguments must be valid JSON"},
		{`{"query":"ok","query":"ok"}`, "web_search arguments must be valid JSON"},
		{`{"bad\u001b[31m\u0007\n\"key":0,"other":false}`, `web_search field "bad&#x1b;[31m&#x07;&#x0a;&quot;key" is not supported`},
		{`{"query":"ok","allowed_domains":null}`, `web_search field "allowed_domains" must be an array of strings`},
		{`{"query":"ok","blocked_domains":["one",null]}`, `web_search field "blocked_domains" item 1 must be a string`},
		{`{"query":"ok","allowed_domains":["one"],"blocked_domains":["two"]}`, "web_search accepts only one non-empty domain filter"},
		{`{"query":"🍋茶","blocked_domains":["","https://example.com/path"],"allowed_domains":[]}`, unavailable},
	}
	var w Workspace
	for _, tc := range cases {
		action, err := w.Prepare(context.Background(), model.Call{Name: "web_search", Arguments: tc.raw})
		if action != nil || err == nil || err.Error() != tc.want {
			t.Errorf("%s: got %v; want %s", tc.raw, err, tc.want)
		}
	}
}
