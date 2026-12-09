package session

import (
	"encoding/json"
	"errors"
	"unicode/utf8"
)

// CheckpointMeta identifies the runtime, host tool descriptors, and model at save time.
type CheckpointMeta struct {
	LibFXVersion   string `json:"libfxVersion"`
	ToolSchemaHash string `json:"toolSchemaHash"`
	Model          string `json:"model"`
}

var errCheckpointMeta = errors.New("invalid checkpoint metadata")

func (m CheckpointMeta) valid() bool {
	for _, field := range []string{m.LibFXVersion, m.ToolSchemaHash, m.Model} {
		if len(field) > 1024 || !utf8.ValidString(field) {
			return false
		}
	}
	return true
}

func ParseCheckpointMeta(raw json.RawMessage) (CheckpointMeta, error) {
	var meta CheckpointMeta
	if raw == nil {
		return meta, nil
	}
	var fields map[string]json.RawMessage
	if !utf8.Valid(raw) || json.Unmarshal(raw, &fields) != nil || fields == nil {
		return meta, errCheckpointMeta
	}
	for key, target := range map[string]*string{"libfxVersion": &meta.LibFXVersion, "toolSchemaHash": &meta.ToolSchemaHash, "model": &meta.Model} {
		if v, ok := fields[key]; ok && (len(v) == 0 || v[0] != '"' || json.Unmarshal(v, target) != nil) {
			return CheckpointMeta{}, errCheckpointMeta
		}
	}
	if !meta.valid() {
		return CheckpointMeta{}, errCheckpointMeta
	}
	return meta, nil
}

func (s *Session) RestoredCheckpointMeta() CheckpointMeta {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.ImportedCheckpointMeta == nil {
		return CheckpointMeta{}
	}
	return *s.state.ImportedCheckpointMeta
}
