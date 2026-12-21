package session

import (
	"strings"
	"testing"
)

func TestMissingResultEscapesHandle(t *testing.T) {
	s := NewEphemeral(t.TempDir())
	_, err := s.ToolResult("bad\x1b[31m\x07\n\"handle")
	if err == nil || !strings.HasPrefix(err.Error(), "read_tool_result failed for handle bad&#x1b;[31m&#x07;&#x0a;&quot;handle: ResultHandleNotFound.") {
		t.Fatal(err)
	}
}
