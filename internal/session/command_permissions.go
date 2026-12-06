package session

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"runtime"
	"unicode/utf8"
)

// fx writes UTF-8 identities as strings and arbitrary bytes as base64 objects.
type permissionBytes string

func (v *permissionBytes) UnmarshalJSON(data []byte) error {
	if len(data) > 0 && data[0] == '"' {
		var text string
		if err := json.Unmarshal(data, &text); err != nil {
			return err
		}
		*v = permissionBytes(text)
		return nil
	}
	var obj struct {
		Encoding string
		Data     *string
	}
	if err := json.Unmarshal(data, &obj); err != nil {
		return err
	}
	if obj.Encoding != "base64" || obj.Data == nil {
		return errors.New("invalid permission identity")
	}
	raw, err := base64.StdEncoding.Strict().DecodeString(*obj.Data)
	if err == nil {
		*v = permissionBytes(raw)
	}
	return err
}

func (v permissionBytes) MarshalJSON() ([]byte, error) {
	if utf8.ValidString(string(v)) {
		return json.Marshal(string(v))
	}
	return json.Marshal(map[string]string{"encoding": "base64", "data": base64.StdEncoding.EncodeToString([]byte(v))})
}

type commandRule struct {
	ID         uint64          `json:"id"`
	Kind       string          `json:"kind"`
	Canonical  permissionBytes `json:"canonical"`
	Display    permissionBytes `json:"display_identity"`
	Decision   string          `json:"decision"`
	Generation uint64          `json:"generation"`
}

type commandPermissions struct {
	Version       int           `json:"schema_version"`
	Next          uint64        `json:"next_generation"`
	Rules         []commandRule `json:"rules"`
	AfterMessages int           `json:"after_messages,omitempty"`
}

func (p *commandPermissions) valid() bool {
	if p.Version != 2 || p.Next == 0 || p.Rules == nil || len(p.Rules) > 1024 || p.AfterMessages < 0 {
		return false
	}
	ids := make(map[uint64]bool)
	keys := make(map[permissionBytes]bool)
	for _, r := range p.Rules {
		if r.Kind != "command" || (r.Decision != "allow" && r.Decision != "deny") ||
			r.ID == 0 || r.ID > r.Generation || r.Generation >= p.Next || ids[r.ID] || keys[r.Canonical] ||
			len(r.Canonical) == 0 || len(r.Canonical) > 4096 || len(r.Display) == 0 || len(r.Display) > 4096 {
			return false
		}
		ids[r.ID], keys[r.Canonical] = true, true
	}
	return true
}

func readCommandPermissions(path string) (*commandPermissions, error) {
	f, err := openSnapshotFile(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	const limit = 1 << 20
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	var p commandPermissions
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if len(data) > limit || !utf8.Valid(data) || d.Decode(&p) != nil || d.Decode(new(json.RawMessage)) != io.EOF || !p.valid() {
		return nil, errors.New("gx cannot import these saved permission rules")
	}
	if len(p.Rules) == 0 {
		return nil, nil
	}
	return &p, nil
}

func (s *Session) CommandDecision(command, cwd, execution string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.state.CommandPermissions
	if p == nil {
		return ""
	}
	osName := runtime.GOOS
	if osName == "darwin" {
		osName = "macos"
	}
	var key []byte
	for _, field := range []string{"fx-permission-state-v2", command, cwd, execution, osName} {
		key = binary.BigEndian.AppendUint64(key, uint64(len(field)))
		key = append(key, field...)
	}
	for _, r := range p.Rules {
		if r.Canonical == permissionBytes(key) {
			return r.Decision
		}
	}
	return ""
}

// SavedPermissionRule describes a rule as shown to the session owner.
type SavedPermissionRule struct {
	ID       uint64
	Decision string
	Identity string
}

func (s *Session) SavedPermissionRules() []SavedPermissionRule {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := s.state.CommandPermissions
	if p == nil {
		return nil
	}
	rules := make([]SavedPermissionRule, len(p.Rules))
	for i, r := range p.Rules {
		rules[i] = SavedPermissionRule{ID: r.ID, Decision: r.Decision, Identity: string(r.Display)}
	}
	return rules
}
