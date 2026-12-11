package hooks

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"

	"gx/internal/profile"
)

func TestHookAnswersReadExactFieldsForTheEvent(t *testing.T) {
	tests := []struct{ event, reply, decision, detail string }{
		{"PreToolUse", `{"Decision":"block","Reason":"wrong case"}`, "proceed", ""},
		{"PreToolUse", `{"decision":"block","reason":"guard"}`, "deny", ""},
		{"PreToolUse", `{"decision":"block","hookSpecificOutput":{"PermissionDecision":"defer"}}`, "deny", ""},
		{"PreToolUse", `{"decision":"block","hookSpecificOutput":{"permissionDecision":"defer"}}`, "proceed", ""},
		{"PreToolUse", `{"decision":"approve","decision":"block"}`, "proceed", "stdout is not valid JSON"},
		{"PreToolUse", `{"decision":"block","systemMessage":"partial","hookSpecificOutput":{"updatedInput":null}}`, "proceed", "updatedInput must be an object"},
		{"Stop", `{"reason":false,"hookSpecificOutput":{"permissionDecision":[]}}`, "proceed", ""},
		{"PermissionRequest", `{"hookSpecificOutput":{"decision":{"behavior":"ask"}}}`, "proceed", "decision.behavior must be allow or deny"},
	}
	for _, tt := range tests {
		r := Outcome{Event: tt.event, Decision: "proceed"}
		r.apply(profile.Hook{ID: "check"}, tt.reply, "", nil, false)
		r.finish()
		if r.Decision != tt.decision {
			t.Errorf("%s %s: got %s", tt.event, tt.reply, r.Decision)
		}
		if tt.detail == "" {
			if len(r.Notices) != 0 {
				t.Errorf("%s: %v", tt.reply, r.Notices)
			}
		} else if len(r.Notices) != 1 || r.Notices[0].Kind != "failure" || !strings.HasSuffix(r.Notices[0].Text, tt.detail) {
			t.Errorf("%s: %v", tt.reply, r.Notices)
		}
	}
}

func TestHookMergeCutsOnlyWinningReasonAndReportsCutsInOrder(t *testing.T) {
	r := Outcome{Event: "PreToolUse", Decision: "proceed"}
	long := strings.Repeat("雪", 10001)
	r.mergeAnswer("one", hookAnswer{decision: "allow", reason: &long, context: &long, stop: &long})
	r.mergeAnswer("two", hookAnswer{decision: "deny", reason: &long, message: &long, input: json.RawMessage(`{}`)})
	r.finish()
	if r.UpdatedInput != nil || r.DecidedBy == nil || *r.DecidedBy != "two" {
		t.Fatal(r.Decision, r.UpdatedInput)
	}
	for _, p := range []*string{r.Reason, r.Context, r.Stop, &r.Notices[0].Text} {
		if p == nil || *p != strings.Repeat("雪", 10000) {
			t.Fatal("incorrect UTF-8 truncation")
		}
	}
	var got []string
	for _, n := range r.Notices[1:] {
		got = append(got, n.Text)
	}
	want := []string{"two: the message was cut to 10000 characters", "two: the reason was cut to 10000 characters", "one: the added context was cut to 10000 characters", "one: the stop reason was cut to 10000 characters"}
	if !slices.Equal(got, want) {
		t.Fatal(got)
	}
}

func TestReplacementOutputRendersDecodedJSONInSourceOrder(t *testing.T) {
	r := Outcome{Event: "PostToolUse", Decision: "proceed"}
	r.apply(profile.Hook{ID: "edit"}, `{"hookSpecificOutput":{"updatedMCPToolOutput":"fallback","updatedToolOutput":{"z":1.0,"a":["\u0061\n",1e3,9223372036854775808,-0,"\u0001"]}}}`, "", nil, false)
	if r.Output == nil || *r.Output != `{"z":1,"a":["a\n",1000,9223372036854775808,-0,"\u0001"]}` {
		t.Fatal(r.Output, r.Notices)
	}
}
