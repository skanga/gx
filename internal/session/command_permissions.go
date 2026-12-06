package session

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"math"
	"runtime"
	"slices"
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
	if len(p.Rules) == 0 && p.Next == 1 {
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
	key := commandKey(command, cwd, execution)
	for _, r := range p.Rules {
		if r.Canonical == key {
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

func commandKey(command, cwd, execution string) permissionBytes {
	osName := runtime.GOOS
	if osName == "darwin" {
		osName = "macos"
	}
	var key []byte
	for _, field := range []string{"fx-permission-state-v2", command, cwd, execution, osName} {
		key = binary.BigEndian.AppendUint64(key, uint64(len(field)))
		key = append(key, field...)
	}
	return permissionBytes(key)
}

func (s *snapshot) validPermissionHistory() bool {
	last := -1
	for _, p := range s.PermissionHistory {
		if !p.valid() || p.AfterMessages <= last {
			return false
		}
		last = p.AfterMessages
	}
	if p := s.CommandPermissions; p != nil {
		return p.valid() && p.AfterMessages > last
	}
	return last < 0
}

func (s *snapshot) trimPermissionHistory(end int) {
	for s.CommandPermissions != nil && end <= s.CommandPermissions.AfterMessages {
		n := len(s.PermissionHistory)
		if n == 0 {
			s.CommandPermissions = nil
			return
		}
		s.CommandPermissions = &s.PermissionHistory[n-1]
		s.PermissionHistory = s.PermissionHistory[:n-1]
	}
}

// PermissionChange holds the exact rule and generation presented for confirmation.
type PermissionChange struct {
	session *Session
	rule    commandRule
	revoke  bool
}

func (c PermissionChange) RuleID() uint64 { return c.rule.ID }

func (c PermissionChange) Identity() string { return string(c.rule.Display) }

func (s *Session) PrepareCommandRule(command, cwd, execution, display, decision string) (PermissionChange, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := commandKey(command, cwd, execution)
	if command == "" || len(key) > 4096 || len(display) == 0 || len(display) > 4096 || (decision != "allow" && decision != "deny") {
		return PermissionChange{}, errors.New("invalid saved-session command rule")
	}
	r := commandRule{Kind: "command", Canonical: key, Display: permissionBytes(display), Decision: decision}
	if p := s.state.CommandPermissions; p != nil {
		for _, old := range p.Rules {
			if old.Canonical == key {
				r.ID, r.Generation = old.ID, old.Generation
				break
			}
		}
	}
	return PermissionChange{session: s, rule: r}, nil
}

func (s *Session) PrepareRevokeRule(id uint64) (PermissionChange, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.state.CommandPermissions; p != nil {
		for _, r := range p.Rules {
			if r.ID == id {
				return PermissionChange{session: s, rule: r, revoke: true}, nil
			}
		}
	}
	return PermissionChange{}, errors.New("saved-session permission rule not found")
}

func (c PermissionChange) Apply() error {
	s := c.session
	if s == nil {
		return errors.New("missing permission change")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.memory {
		return errors.New("saved-session permission rules require an active saved session")
	}
	next := s.state
	p := commandPermissions{Version: 2, Next: 1, Rules: []commandRule{}}
	if old := next.CommandPermissions; old != nil {
		p = *old
		p.Rules = slices.Clone(old.Rules)
		if old.AfterMessages < len(next.Messages) {
			next.PermissionHistory = append(slices.Clip(next.PermissionHistory), *old)
		}
	}
	if p.Next == math.MaxUint64 {
		return errors.New("saved-session permission rule generations exhausted")
	}
	r := c.rule
	i := slices.IndexFunc(p.Rules, func(old commandRule) bool { return old.Canonical == r.Canonical })
	if (i < 0 && r.ID != 0) || (i >= 0 && (r.ID != p.Rules[i].ID || r.Generation != p.Rules[i].Generation)) {
		return errors.New("saved-session permission rule changed before confirmation")
	}
	switch {
	case c.revoke:
		p.Rules = slices.Delete(p.Rules, i, i+1)
	case i >= 0:
		r.Generation = p.Next
		p.Rules[i] = r
	default:
		if len(p.Rules) >= 1024 {
			return errors.New("saved-session permission rule limit reached")
		}
		r.ID, r.Generation = p.Next, p.Next
		p.Rules = append(p.Rules, r)
	}
	p.Next++
	p.AfterMessages = len(next.Messages)
	next.CommandPermissions = &p
	return s.saveMetadata(next)
}
