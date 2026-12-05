package session

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"strings"
	"unicode/utf8"
)

// ResultHandle matches fx's content-addressed text handles.
func ResultHandle(text string) string {
	hash := sha256.New()
	io.WriteString(hash, text)
	return "result-" + hex.EncodeToString(hash.Sum(nil)) + ".txt"
}

// Look up only results already present in this conversation. A handle is never a path.
func (s *Session) ToolResult(handle string) (string, error) {
	const missing = "ResultHandleNotFound: copy the handle from this session's tool result preview"
	s.mu.Lock()
	defer s.mu.Unlock()
	if text, ok := archiveRecord(s.state, handle); ok {
		return text, nil
	}
	if len(handle) != len("result-")+sha256.Size*2+len(".txt") || !strings.HasPrefix(handle, "result-") || !strings.HasSuffix(handle, ".txt") {
		return "", errors.New(missing)
	}
	for i := len(s.state.Messages) - 1; i >= 0; i-- {
		m := s.state.Messages[i]
		if m.Role == "tool" && utf8.ValidString(m.Content) && !strings.ContainsRune(m.Content, 0) && ResultHandle(m.Content) == handle {
			return m.Content, nil
		}
	}
	return "", errors.New(missing)
}
