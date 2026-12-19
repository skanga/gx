package mcp

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestEditAttachedValues(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--env=A=1=2", "x", "--env", "B=", "--", "node", "--header=pass", "--help"}, `{"command":"node","args":["--header=pass","--help"],"env":{"A":"1=2","B":""}}`},
		{[]string{"--no-login", "x", "--header=X-Key=a=b", "https://example.invalid"}, `{"type":"http","url":"https://example.invalid","headers":{"X-Key":"a=b"}}`},
	} {
		edit, err := parseEdit("add", tc.args)
		if err != nil {
			t.Error(err)
			continue
		}
		var got, want any
		if json.Unmarshal(edit.definition, &got) != nil || json.Unmarshal([]byte(tc.want), &want) != nil || !reflect.DeepEqual(got, want) || edit.checkLogin {
			t.Errorf("unexpected edit %s", edit.definition)
		}
	}
}

func TestMCPEditUsage(t *testing.T) {
	for _, tc := range []struct{ cmd, want string }{
		{"add", "gx mcp add needs a NAME."},
		{"add web", "gx mcp add needs a URL, or -- and a command."},
		{"add web --", "gx mcp add needs a command after --."},
		{"add web example.invalid", "'example.invalid' isn't a URL. A stdio server's command goes after --."},
		{"add --env=A=1 web https://w", "--env is for stdio servers; use --header for HTTP."},
		{"add --header A=1 web -- node", "--header is for HTTP servers; use --env for a command."},
		{"add --env A=x --header=B=y x -- node", "--env is for stdio servers and --header for HTTP ones."},
		{"add --env noequals web -- node", "--env needs KEY=VALUE."},
		{"add web --env -- node", "gx mcp add: --env needs a value"},
		{"add web --header= -- node", "--header needs KEY=VALUE."},
		{"add web --project=secret -- node", "gx mcp add: --project doesn't take a value"},
		{"add web --token=secret -- node", "gx mcp add: unknown flag --token"},
		{"remove --profile x", "gx mcp remove: --profile was removed; use --global"},
		{"remove --project --global x", "Use --project or --global, not both."},
		{"remove x -- node", "gx mcp remove takes no command after --."},
	} {
		words := strings.Fields(tc.cmd)
		if _, err := parseEdit(words[0], words[1:]); err == nil || err.Error() != tc.want {
			t.Errorf("%s: got %v, want %s", tc.cmd, err, tc.want)
		}
	}
}
