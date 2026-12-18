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

func missingResult(handle string) error {
	return errors.New("read_tool_result failed for handle " + model.ContextScalar(handle) + ": ResultHandleNotFound. No exact match exists in the active tool-result store; handles are session-scoped and must be copied exactly from the tool result preview.")
}

// Look up only results already present in this conversation. A handle is never a path.
func (s *Session) ToolResult(handle string) (string, error) {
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
		return "", missingResult(handle)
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
		return "", missingResult(handle)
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
	return "", missingResult(handle)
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

// OwnsOutput matches a saved handle against a tool receipt.
func (op *Operation) OwnsOutput(handle string) bool {
	if legacy := op.Legacy; legacy != nil {
		if legacy.Replay == handle || (legacy.ResultMetadata != nil && legacy.Handle == handle) {
			return true
		}
	}
	if details := op.CheckpointCommand; details != nil {
		if details.Handle != nil && *details.Handle == handle {
			return true
		}
		if replay := details.Replay; replay != nil && replay.Handle != nil && string(*replay.Handle) == handle {
			return true
		}
	}
	if op.Status != "completed" && op.Status != "error" {
		return false
	}
	if strings.HasPrefix(handle, "result-") {
		return ResultHandle(op.Result) == handle
	}
	if op.HasShellResult() {
		var snapshot struct {
			Handle    string  `json:"full_output_handle"`
			Output    *string `json:"output"`
			Truncated bool
		}
		if json.Unmarshal([]byte(op.Result), &snapshot) == nil {
			return snapshot.Handle == handle || (strings.HasPrefix(handle, "shell-output-") && snapshot.Output != nil && !snapshot.Truncated && ShellOutputHandle(*snapshot.Output) == handle)
		}
	}
	return false
}

// OutputSource finds the most recent producer before the read. During replay
// later calls may have saved identical output under the same handle.
func (s *Session) OutputSource(beforeID, handle string) model.Call {
	s.mu.Lock()
	defer s.mu.Unlock()
	ops := s.state.Operations
	for i := len(ops) - 1; i >= 0; i-- {
		if ops[i].Call.ID == beforeID {
			ops = ops[:i]
			break
		}
	}
	return FindOutputSource(ops, handle).Call
}

// FindOutputSource resolves a handle using only the supplied earlier receipts.
func FindOutputSource(ops []Operation, handle string) Operation {
	if handle == "" {
		return Operation{}
	}
	for i := len(ops) - 1; i >= 0; i-- {
		if ops[i].Call.Name != "read_tool_result" && ops[i].OwnsOutput(handle) {
			return ops[i]
		}
	}
	return Operation{}
}
