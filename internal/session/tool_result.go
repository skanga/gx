package session

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"unicode/utf8"

	"gx/internal/model"
)

// ResultHandle matches fx's content-addressed text handles.
func ResultHandle(text string) string {
	hash := sha256.New()
	io.WriteString(hash, text)
	return "result-" + hex.EncodeToString(hash.Sum(nil)) + ".txt"
}

// ShellOutputHandle identifies the command text stream stored inside a shell
// result so byte and line lookups use command-output offsets.
func ShellOutputHandle(output string) string {
	return "shell-output-" + strings.TrimPrefix(ResultHandle(output), "result-")
}

// Look up only results already present in this conversation. A handle is never a path.
func (s *Session) ToolResult(handle string) (string, error) {
	const missing = "ResultHandleNotFound: copy the handle from this session's tool result preview"
	s.mu.Lock()
	defer s.mu.Unlock()
	if text, ok := archiveRecord(s.state, handle); ok {
		return text, nil
	}
	if strings.HasPrefix(handle, "shell-output-") && len(handle) == len("shell-output-")+sha256.Size*2+len(".txt") && strings.HasSuffix(handle, ".txt") {
		for i := len(s.state.Operations) - 1; i >= 0; i-- {
			op := s.state.Operations[i]
			if !op.HasShellResult() {
				continue
			}
			var result struct {
				Output    *string `json:"output"`
				Truncated bool
			}
			if json.Unmarshal([]byte(op.Result), &result) == nil && result.Output != nil && !result.Truncated && ShellOutputHandle(*result.Output) == handle {
				return *result.Output, nil
			}
		}
		return "", errors.New(missing)
	}
	for i := len(s.state.Operations) - 1; i >= 0; i-- {
		op := s.state.Operations[i]
		if op.Legacy != nil && op.Legacy.ResultMetadata != nil && op.Legacy.Handle == handle && op.Legacy.HasBody {
			return op.Result, nil
		}
	}
	if recovered := s.state.RecoveredOutputs; recovered != nil {
		if text, found := recovered.Results[handle]; found {
			return text, nil
		}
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
	if text, ok := s.gatewayResult(handle); ok {
		return text, nil
	}
	return "", errors.New(missing)
}

func (s *Session) HasGatewayResult(handle string) bool {
	if !strings.HasPrefix(handle, "result-") || len(handle) != len("result-.txt")+sha256.Size*2 {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.gatewayResult(handle)
	return ok
}

// Called with the session locked. Hosted results belong to the conversation that received them.
func (s *Session) gatewayResult(handle string) (string, bool) {
	for i := len(s.state.Messages) - 1; i >= 0; i-- {
		g := s.state.Messages[i].Gateway
		if g == nil {
			continue
		}
		for _, raw := range g.Parts {
			if _, text, ok := model.ParseGatewayResult(raw); ok && ResultHandle(text) == handle {
				return text, true
			}
		}
	}
	return "", false
}
