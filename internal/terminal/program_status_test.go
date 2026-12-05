package terminal

import (
	"encoding/base64"
	"strings"
	"testing"
	"unicode/utf8"

	"gx/internal/agent"
)

func TestPermissionStatus(t *testing.T) {
	for _, tc := range []struct{ label, scope, want string }{
		{"shell.run git push", "", "shell.run git push [1] Yes [2] No"},
		{"read_file a\n\x1b\x80\u009fb", "test\tfile", "read_file a b [1] Yes [2] Yes, for this session: test file [3] No"},
	} {
		got := permissionStatus(agent.ApprovalPrompt{Label: tc.label, SessionScope: tc.scope})
		want := "\x1b]7501;state=blocked:kind=permission:app=gx:msg=" + base64.StdEncoding.EncodeToString([]byte(tc.want)) + "\x1b\\"
		if got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	long := strings.Repeat("水", 3000)
	got := permissionStatus(agent.ApprovalPrompt{Label: long, SessionScope: long})
	_, encoded, ok := strings.Cut(got, ":msg=")
	message, err := base64.StdEncoding.DecodeString(strings.TrimSuffix(encoded, "\x1b\\"))
	if !ok || err != nil || len(got) > 4096 || len(message) > 2048 || !utf8.Valid(message) ||
		!strings.Contains(string(message), "... [1] Yes [2] Yes, for this session: ") ||
		!strings.HasSuffix(string(message), "... [3] No") {
		t.Fatalf("incorrect clipping in %q", message)
	}
}
