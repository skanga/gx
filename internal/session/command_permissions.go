package session

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"slices"

	"gx/internal/jsonwire"
	"gx/internal/permissions"
)

// Older native gx snapshots wrote binary identities as sorted JSON maps.
// Only native reads accept that field order. Imported fx rules use DurableText directly.
type permissionBytes string

func (v *permissionBytes) UnmarshalJSON(data []byte) error {
	if rest, ok := bytes.CutPrefix(data, []byte(`{"data":`)); ok {
		if payload, ok := bytes.CutSuffix(rest, []byte(`,"encoding":"base64"}`)); ok {
			data = append(append([]byte(`{"encoding":"base64","data":`), payload...), '}')
		}
	}
	return json.Unmarshal(data, (*jsonwire.DurableText)(v))
}

func (v permissionBytes) MarshalJSON() ([]byte, error) {
	return jsonwire.DurableText(v).MarshalJSON()
}

type savedPermissionRule struct {
	ID         uint64          `json:"id"`
	Kind       string          `json:"kind"`
	Canonical  permissionBytes `json:"canonical"`
	Display    permissionBytes `json:"display_identity"`
	Decision   string          `json:"decision"`
	Generation uint64          `json:"generation"`
}

type savedPermissionState struct {
	Version       int                   `json:"schema_version"`
	Next          uint64                `json:"next_generation"`
	Rules         []savedPermissionRule `json:"rules"`
	AfterMessages int                   `json:"after_messages,omitempty"`
}

func (p *savedPermissionState) valid() bool {
	if p.Version != 2 || p.Next == 0 || p.Rules == nil || len(p.Rules) > 1024 || p.AfterMessages < 0 {
		return false
	}
	ids := make(map[uint64]bool)
	keys := make(map[permissions.ExactKey]bool)
	for _, r := range p.Rules {
		key := r.key()
		if !key.Supported() || (r.Decision != "allow" && r.Decision != "deny") ||
			r.ID == 0 || r.ID > r.Generation || r.Generation >= p.Next || ids[r.ID] || keys[key] ||
			len(r.Canonical) == 0 || len(r.Canonical) > 4096 || len(r.Display) == 0 || len(r.Display) > 4096 {
			return false
		}
		ids[r.ID], keys[key] = true, true
	}
	return true
}

func readSavedPermissions(path string) (*savedPermissionState, error) {
	return readLegacyPermissionFile(path, true)
}

func readLegacyPermissionFile(path string, migrate bool) (*savedPermissionState, error) {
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
	if len(data) == 0 || len(data) > limit {
		return nil, legacyFormatError("permissions.json can't be read (PermissionStateTooLarge)")
	}
	p, err := parseFXPermissions(data)
	if err != nil {
		return nil, legacyFormatError("permissions.json can't be read (InvalidPermissionState)")
	}
	if migrate && p.Version != 2 {
		if p.Version != 1 || !p.migrateLegacyRules() {
			return nil, legacyFormatError("permissions.json can't be migrated (InvalidPermissionState)")
		}
		p.Version = 2
	}
	return p.nonEmpty(), nil
}

// Inspection checks the wire format without authorizing the rules for use.
// Resume must additionally recognize or migrate the recorded version.
func parseFXPermissions(data []byte) (*savedPermissionState, error) {
	if len(data) > 1<<20 {
		return nil, ErrInvalidSessionFormat
	}
	return parsePermissionState(data, false)
}

// Native snapshots also save the message boundary of each rule change.
// Decode decisions with exact field names and reject duplicate keys just
// as for imported sessions. A later decision must never shadow a denial.
func (p *savedPermissionState) UnmarshalJSON(data []byte) error {
	state, err := parsePermissionState(data, true)
	if err != nil || state.Version != 2 {
		return ErrInvalidSessionFormat
	}
	*p = *state
	return nil
}

func parsePermissionState(data []byte, native bool) (*savedPermissionState, error) {
	// fx field names are exact. Decoding straight into a Go struct would
	// accept case variants and let later duplicate decisions replace earlier ones.
	var fields fxBodyFields
	var version uint8
	var rules []fxBodyFields
	p := savedPermissionState{Version: 2}
	if !jsonwire.Valid(data) || !jsonwire.ValidWithinDepth(string(data), 4) ||
		json.Unmarshal(data, &fields) != nil {
		return nil, ErrInvalidSessionFormat
	}
	if native && fields["after_messages"] != nil {
		if !fields.required("after_messages", &p.AfterMessages) {
			return nil, ErrInvalidSessionFormat
		}
		delete(fields, "after_messages")
	}
	if len(fields) != 3 ||
		!fields.required("schema_version", &version) || !fields.required("next_generation", &p.Next) ||
		!fields.required("rules", &rules) || len(rules) > 1024 {
		return nil, ErrInvalidSessionFormat
	}
	p.Rules = make([]savedPermissionRule, len(rules))
	for i, fields := range rules {
		r := &p.Rules[i]
		var canonical, display any = &r.Canonical, &r.Display
		if !native {
			canonical, display = (*jsonwire.DurableText)(&r.Canonical), (*jsonwire.DurableText)(&r.Display)
		}
		if len(fields) != 6 || !fields.required("id", &r.ID) || !fields.required("kind", &r.Kind) ||
			!fields.required("canonical", canonical) ||
			!fields.required("display_identity", display) ||
			!fields.required("decision", &r.Decision) || !fields.required("generation", &r.Generation) {
			return nil, ErrInvalidSessionFormat
		}
	}
	if !p.valid() {
		return nil, ErrInvalidSessionFormat
	}
	p.Version = int(version)
	return &p, nil
}

func decodeSavedPermissions(data []byte) (*savedPermissionState, error) {
	p, err := parseFXPermissions(data)
	if err != nil || p.Version != 2 {
		return nil, errors.New("gx cannot import these saved permission rules")
	}
	return p.nonEmpty(), nil
}

func (p *savedPermissionState) nonEmpty() *savedPermissionState {
	if len(p.Rules) == 0 && p.Next == 1 {
		return nil
	}
	return p
}

func (p *savedPermissionState) migrateLegacyRules() bool {
	rules := make([]savedPermissionRule, 0, len(p.Rules))
	seen := make(map[permissions.ExactKey]int)
	for _, rule := range p.Rules {
		if rule.Kind == "command" {
			key, backend, ok := permissions.MigrateCommandKey(string(rule.Canonical))
			if !ok {
				return false
			}
			if rule.Decision == "allow" && backend != "none" {
				continue
			}
			rule.Canonical = permissionBytes(key.Canonical)
		}
		i, exists := seen[rule.key()]
		if !exists {
			seen[rule.key()] = len(rules)
			rules = append(rules, rule)
			continue
		}
		old := &rules[i]
		if rule.Decision != old.Decision {
			if rule.Decision == "deny" {
				*old = rule
			}
			continue
		}
		if rule.Generation > old.Generation || (rule.Generation == old.Generation && rule.Display < old.Display) {
			old.Display = rule.Display
		}
		old.ID = min(old.ID, rule.ID)
		old.Generation = max(old.Generation, rule.Generation)
	}
	slices.SortFunc(rules, func(a, b savedPermissionRule) int { return cmp.Compare(a.ID, b.ID) })
	p.Rules = rules
	return true
}

func (r savedPermissionRule) key() permissions.ExactKey {
	return permissions.ExactKey{Kind: r.Kind, Canonical: string(r.Canonical)}
}

func (s *Session) HasSavedRules() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.state.SavedPermissions != nil && len(s.state.SavedPermissions.Rules) > 0
}

func (s *Session) RuleDecision(key permissions.ExactKey) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if p := s.state.SavedPermissions; p != nil && key.Kind != "" {
		for _, r := range p.Rules {
			if r.key() == key {
				return r.Decision
			}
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
	p := s.state.SavedPermissions
	if p == nil {
		return nil
	}
	rules := make([]SavedPermissionRule, len(p.Rules))
	for i, r := range p.Rules {
		rules[i] = SavedPermissionRule{ID: r.ID, Decision: r.Decision, Identity: string(r.Display)}
	}
	return rules
}

func (s *snapshot) validPermissionHistory() bool {
	last := -1
	for _, p := range s.PermissionHistory {
		if !p.valid() || p.AfterMessages <= last {
			return false
		}
		last = p.AfterMessages
	}
	if p := s.SavedPermissions; p != nil {
		return p.valid() && p.AfterMessages > last
	}
	return last < 0
}

func (s *snapshot) trimPermissionHistory(end int) {
	for s.SavedPermissions != nil && end <= s.SavedPermissions.AfterMessages {
		n := len(s.PermissionHistory)
		if n == 0 {
			s.SavedPermissions = nil
			return
		}
		s.SavedPermissions = &s.PermissionHistory[n-1]
		s.PermissionHistory = s.PermissionHistory[:n-1]
	}
}

// PermissionChange holds the exact rule and generation presented for confirmation.
type PermissionChange struct {
	session *Session
	rule    savedPermissionRule
	revoke  bool
}

func (c PermissionChange) RuleID() uint64 { return c.rule.ID }

func (c PermissionChange) Identity() string { return string(c.rule.Display) }

func (s *Session) PrepareRule(key permissions.ExactKey, display, decision string) (PermissionChange, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !key.ValidForSave() || len(display) == 0 || len(display) > 4096 || (decision != "allow" && decision != "deny") {
		return PermissionChange{}, errors.New("invalid saved-session permission rule")
	}
	r := savedPermissionRule{Kind: key.Kind, Canonical: permissionBytes(key.Canonical), Display: permissionBytes(display), Decision: decision}
	if p := s.state.SavedPermissions; p != nil {
		for _, old := range p.Rules {
			if old.key() == key {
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
	if p := s.state.SavedPermissions; p != nil {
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
	if s.lock == nil {
		return os.ErrClosed
	}
	next := s.state
	p := savedPermissionState{Version: 2, Next: 1, Rules: []savedPermissionRule{}}
	if old := next.SavedPermissions; old != nil {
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
	i := slices.IndexFunc(p.Rules, func(old savedPermissionRule) bool { return old.key() == r.key() })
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
	next.SavedPermissions = &p
	if next.ActiveAt == 0 {
		s.state = next
		return nil
	}
	return s.saveMetadata(next)
}
