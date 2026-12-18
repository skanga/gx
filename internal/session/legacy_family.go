package session

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"unicode"

	"gx/internal/jsonwire"
	"gx/internal/profile"
)

type legacyChild struct {
	indexed    bool
	ID         string
	Kind       string
	Persistent *struct {
		Agent        string
		Instructions *string
	}
	Phase      string
	Generation *uint64 `json:"work_generation"`
	Active     *struct {
		ID          *string
		Fingerprint string `json:"request_fingerprint"`
		Message     *string
		Intent      *string   `json:"root_user_intent_context"`
		Messages    []*string `json:"root_user_messages"`
		Complete    *bool     `json:"root_user_evidence_complete"`
		Mode        string    `json:"permission_mode"`
		Created     *int64    `json:"created_at_ms"`
	}
	LastWork    *string `json:"last_work_id"`
	Fingerprint *string `json:"last_request_fingerprint"`
	Outcome     *string `json:"last_outcome"`
	Failure     *string `json:"last_failure"`
}

func readLegacyChildren(dir, parent string) ([]legacyChild, error) {
	if err := checkStoreDirectory(dir); err != nil {
		return nil, err
	}
	f, err := openSnapshotFile(filepath.Join(dir, "children.json"))
	if errors.Is(err, os.ErrNotExist) {
		return indexedLegacyChildren(dir, parent)
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	const limit = 512 << 10
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	var reg struct {
		Version    uint64 `json:"schema_version"`
		Parent     string `json:"parent_id"`
		Generation *uint64
		Children   []json.RawMessage
	}
	decode := json.NewDecoder(bytes.NewReader(raw))
	decode.DisallowUnknownFields()
	if len(raw) > limit || !jsonwire.Valid(raw) || !jsonwire.ValidWithinDepth(string(raw), 16) {
		return nil, ErrInvalidSessionFormat
	}
	if decode.Decode(&reg) != nil || reg.Parent != parent || reg.Generation == nil || reg.Children == nil || len(reg.Children) > MaxOpenChildren {
		return nil, ErrInvalidSessionFormat
	}
	if reg.Version != 1 && reg.Version != 2 {
		return nil, ErrUnsupportedVersion
	}
	keys := "id kind persistent phase work_generation active last_work_id last_request_fingerprint last_outcome"
	if reg.Version == 2 {
		keys += " last_failure"
	}
	var children []legacyChild
	ids, names := map[string]bool{}, map[string]bool{}
	for _, raw := range reg.Children {
		var fields map[string]json.RawMessage
		var c legacyChild
		decode := json.NewDecoder(bytes.NewReader(raw))
		decode.DisallowUnknownFields()
		if json.Unmarshal(raw, &fields) != nil || !recoveryFields(fields, keys) || decode.Decode(&c) != nil || !validID(c.ID) || c.ID == parent || ids[c.ID] || c.Generation == nil {
			return nil, ErrInvalidSessionFormat
		}
		ids[c.ID] = true
		switch c.Kind {
		case "persistent":
			p := c.Persistent
			if p == nil || !agentNamePattern.MatchString(p.Agent) || names[p.Agent] || p.Instructions == nil || len(*p.Instructions) > 64<<10 || strings.ContainsRune(*p.Instructions, 0) {
				return nil, ErrInvalidSessionFormat
			}
			names[p.Agent] = true
		case "one_off":
			if c.Persistent != nil {
				return nil, ErrInvalidSessionFormat
			}
		default:
			return nil, ErrInvalidSessionFormat
		}
		switch c.Phase {
		case "running", "awaiting_approval":
			a := c.Active
			if a == nil || a.ID == nil || !validLegacyFingerprint(a.Fingerprint) || a.Created == nil || a.Message == nil || a.Intent == nil || a.Complete == nil || a.Messages == nil || len(a.Messages) > 256 || (a.Mode != "auto" && a.Mode != "ask" && a.Mode != "yolo") {
				return nil, ErrInvalidSessionFormat
			}
			for _, msg := range a.Messages {
				if msg == nil {
					return nil, ErrInvalidSessionFormat
				}
			}
		case "idle", "interrupted", "finished":
			if c.Active != nil {
				return nil, ErrInvalidSessionFormat
			}
		default:
			return nil, ErrInvalidSessionFormat
		}
		if c.Fingerprint != nil && !validLegacyFingerprint(*c.Fingerprint) {
			return nil, ErrInvalidSessionFormat
		}
		if c.Outcome != nil {
			switch *c.Outcome {
			case "completed", "cancelled", "failed", "lost", "interrupted":
			default:
				return nil, ErrInvalidSessionFormat
			}
		}
		if c.Failure != nil && (c.Outcome == nil || *c.Outcome != "failed" || c.LastWork == nil || *c.Failure == "" || len(*c.Failure) > 256 || strings.IndexFunc(*c.Failure, unicode.IsControl) >= 0) {
			return nil, ErrInvalidSessionFormat
		}
		children = append(children, c)
	}
	return children, nil
}

func validLegacyFingerprint(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// Retain every source lease until the parent snapshot has been published.
type legacyFamilyImport struct {
	bulk    bool
	locks   []*os.File
	root    string
	leftOut []ConversionFile
}

func (family *legacyFamilyImport) close() {
	for i := len(family.locks) - 1; i >= 0; i-- {
		family.locks[i].Close()
	}
}

func (c legacyChild) work(state snapshot) ChildWork {
	work := state.childWork()
	work.Report = "final"
	work.Instructions = *c.Persistent.Instructions
	if purpose := childPurpose(work.Instructions); purpose != "" {
		work.Purpose = purpose
	}
	work.Outcome = "interrupted"
	if c.Active == nil && c.Outcome != nil && *c.Outcome != "lost" {
		work.Outcome = *c.Outcome
	}
	return work
}

// The registry is applied after the turns, just as fx appends its imported
// child records. Publish the parent only after its named children are durable.
func (s *Session) restoreLegacyChildren(dir string, state *snapshot, children []legacyChild, family *legacyFamilyImport) error {
	for _, c := range children {
		if !c.indexed && (c.Persistent == nil || (c.Active == nil && c.LastWork == nil)) {
			continue
		}
		if s.childDepth >= maxChildDepth {
			return ErrInvalidSessionFormat
		}
		dest, err := childProfile(s.canonicalProfile, s.id, true)
		if err != nil {
			return err
		}
		source := filepath.Join(filepath.Dir(dir), c.ID)
		if err := s.importLegacyChild(source, dest, state.workspace(), c, family); err != nil {
			if errors.Is(err, errMissingIndexedChild) {
				continue
			}
			return err
		}
		if c.indexed {
			state.LegacyIndexedChildren = append(state.LegacyIndexedChildren, c.ID)
			continue
		}
		if state.Children == nil {
			state.Children = make(map[string]string)
		}
		state.Children[c.Persistent.Agent] = c.ID
		state.ChildOrder = append(state.ChildOrder, c.Persistent.Agent)
	}
	return nil
}

var errMissingIndexedChild = errors.New("indexed child source is missing")

func (s *Session) importLegacyChild(source, dest, repo string, c legacyChild, family *legacyFamilyImport) error {
	info, err := os.Lstat(source)
	if errors.Is(err, os.ErrNotExist) {
		if c.indexed {
			return errMissingIndexedChild
		}
		missing, err := openLostFXChild(dest, repo, fxChild{id: c.ID, outcome: "lost", spawn: json.RawMessage(`{}`)})
		if err != nil {
			return err
		}
		return missing.Close()
	}
	if err != nil {
		return err
	}
	if !info.IsDir() || (runtime.GOOS != "windows" && info.Mode().Perm()&0022 != 0) {
		return ErrUnsafeRecoveryPath
	}
	meta, err := readLegacyHeader(source, c.ID)
	if err != nil {
		return err
	}
	if !meta.Child || !filepath.IsAbs(meta.Origin) || !filepath.IsAbs(meta.Workspace) {
		return ErrInvalidSessionFormat
	}
	target, err := sessionDir(dest, meta.Workspace)
	if err != nil {
		return err
	}
	if err := ensureDir(target); err != nil {
		return err
	}
	child, err := lockSession(target, repo, c.ID)
	if err != nil {
		return err
	}
	child.childDepth = s.childDepth + 1
	err = child.importLegacy(source, repo, c.ID, true, &c, family)
	return errors.Join(err, child.Close())
}

func (c legacyChild) setChildWork(state *snapshot) error {
	if !c.indexed && state.Model == nil {
		return ErrInvalidSessionFormat
	}
	if c.indexed {
		work := state.childWork()
		state.ChildWork = &work
		return nil
	}
	work := c.work(*state)
	state.ChildWork = &work
	state.AgentProfile = &profile.AgentProfile{Name: "main", Model: state.Model.ID, Provider: state.Model.Connection, Effort: state.Effort}
	return nil
}

func inspectLegacyAddress(base string, parts []string, tail int) (Detail, error) {
	id := parts[0]
	for i, name := range parts[1:] {
		dir := filepath.Join(base, id)
		if err := checkStoreDirectory(dir); err != nil {
			return Detail{}, err
		}
		meta, err := readLegacyHeader(dir, id)
		if err != nil {
			return Detail{}, err
		}
		if meta.Child != (i > 0) {
			return Detail{}, os.ErrNotExist
		}
		children, err := readLegacyChildren(filepath.Join(dir, "subagent"), id)
		if err != nil {
			return Detail{}, err
		}
		var roster fxFamily
		for j, c := range children {
			if c.Persistent != nil && (c.Active != nil || c.LastWork != nil) {
				roster.children = append(roster.children, fxChild{id: c.ID, name: c.Persistent.Agent, seq: uint64(j + 1)})
			}
		}
		id, err = roster.named(strings.Join(parts[:i+1], "/"), name)
		if err != nil {
			return Detail{}, err
		}
	}
	d, err := inspectLegacyMember(filepath.Join(base, id), id, tail, true)
	d.Address = strings.Join(parts, "/")
	return d, err
}
