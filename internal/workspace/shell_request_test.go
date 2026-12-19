package workspace

import "testing"

func TestShellActionInference(t *testing.T) {
	for _, tc := range []struct{ args, action string }{
		{`{"command":"pwd","tty":true,"session_id":null,"chars":" NuLl "}`, "run"},
		{`{"command":"pwd","chars":"","session_id":"","force":false,"reload":false}`, "run"},
		{`{"session_id":"shell-1","chars":""}`, "interact"},
		{`{"session_id":"shell-1","force":false}`, "stop"},
		{`{"request":{"session_id":"shell-1","yield_time_ms":10,"tty":false}}`, "interact"},
		{`{"action":"stop","session_id":"shell-1","command":"","tty":false}`, "stop"},
		{`{"action":"run","command":"pwd","timeout_ms":"null","force":false}`, "run"},
		{`{"session_id":"shell-1"}`, ""},
		{`{"session_id":"shell-1","command":""}`, ""},
		{`{"command":"pwd","session_id":"shell-1"}`, ""},
		{`{"command":"pwd","chars":"y"}`, ""},
		{`{"command":"pwd","force":true}`, ""},
		{`{"command":"pwd","note":""}`, ""},
		{`{"command":"pwd","note":null}`, ""},
		{`{"command":"pwd","action":null}`, ""},
		{`{"action":"run","command":"pwd","force":0}`, ""},
		{`{"action":"run","command":"pwd","chars":" "}`, ""},
		{`{"action":"interact","session_id":"null"}`, ""},
	} {
		run, err := ParseShellRun(tc.args)
		if (tc.action == "") != (err != nil) || err == nil && run.Action != tc.action {
			t.Errorf("%s: got %q, %v; want %q", tc.args, run.Action, err, tc.action)
		}
	}
}
