package session

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"

	"gx/internal/jsonwire"
	"gx/internal/model"
)

const v3FrameLimit = 64 << 20

func v3Identifier(s string) bool {
	if len(s) != 32 || s != strings.ToLower(s) {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

func v3Decode(raw []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if !jsonwire.Valid(raw) || !jsonwire.ValidWithinDepth(string(raw), 256) || d.Decode(v) != nil {
		return ErrInvalidSessionFormat
	}
	return nil
}

func v3Metadata(dir, name string, v any) error {
	f, err := openSnapshotFile(filepath.Join(dir, name))
	if err != nil {
		return err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 16<<10+1))
	if err != nil {
		return err
	}
	if len(b) > 16<<10 {
		return ErrInvalidSessionFormat
	}
	return v3Decode(b, v)
}

type v3Frame struct {
	Version    int    `json:"schema_version"`
	Generation string `json:"log_generation"`
	Seq        uint64
	ID         string `json:"event_id"`
	Time       *int64 `json:"timestamp_ms"`
	Kind       string
	Payload    json.RawMessage
}

func validateV3Authority(dir, id string) error {
	var marker struct {
		Version   int    `json:"schema_version"`
		ID        string `json:"session_id"`
		Authority string `json:"authority_id"`
		Format    string `json:"storage_format"`
		Source    string
	}
	if err := v3Metadata(dir, "authority.json", &marker); err != nil {
		return err
	}
	if marker.Version != 1 || marker.ID != id || marker.Format != "event_log_v1" || !v3Identifier(marker.Authority) || marker.Source != "native_create" && marker.Source != "legacy_migration" {
		return ErrInvalidSessionFormat
	}
	return nil
}

// The manifest and checkpoint are projections. Only the generation's commit
// record decides how many bytes of the journal are authoritative.
func readV3History(dir, id string) (legacyHeader, error) {
	h := legacyHeader{ID: id, Version: 3}
	if err := validateV3Authority(dir, id); err != nil {
		return h, err
	}
	f, err := openSnapshotFile(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		return h, err
	}
	defer f.Close()
	first, err := bufio.NewReader(io.LimitReader(f, v3FrameLimit)).ReadBytes('\n')
	var probe struct {
		Generation string `json:"log_generation"`
	}
	if err != nil || json.Unmarshal(first, &probe) != nil || !v3Identifier(probe.Generation) {
		return h, ErrInvalidSessionFormat
	}
	h.generation = probe.Generation
	var commit struct {
		Version    int    `json:"schema_version"`
		ID         string `json:"session_id"`
		Generation string `json:"log_generation"`
		Seq        uint64 `json:"through_seq"`
		Event      string `json:"through_event_id"`
		Bytes      int64  `json:"through_event_log_bytes"`
	}
	if err := v3Metadata(dir, "commit."+h.generation+".json", &commit); err != nil {
		return h, err
	}
	if commit.Version != 1 || commit.ID != id || commit.Generation != h.generation || !v3Identifier(commit.Event) || commit.Seq == 0 || commit.Bytes <= 0 {
		return h, ErrInvalidSessionFormat
	}
	return replayV3Prefix(f, h, commit.Bytes, commit.Seq, commit.Event)
}

func replayV3Prefix(f *os.File, h legacyHeader, length int64, through uint64, event string) (legacyHeader, error) {
	reader := io.NewSectionReader(f, 0, length)
	var err error
	var consumed int64
	var seq uint64
	var last string
	var replacement *v3Replacement
	scanner := bufio.NewScanner(reader)
	scanner.Buffer(make([]byte, 4096), v3FrameLimit)
	scanner.Split(func(data []byte, eof bool) (int, []byte, error) {
		if i := bytes.IndexByte(data, '\n'); i >= 0 {
			return i + 1, data[:i+1], nil
		}
		if eof && len(data) > 0 {
			return 0, nil, ErrInvalidSessionFormat
		}
		return 0, nil, nil
	})
	for scanner.Scan() {
		line := scanner.Bytes()
		consumed += int64(len(line))
		seq++
		var e v3Frame
		if v3Decode(line, &e) != nil || e.Version != 1 || e.Seq != seq || e.Generation != h.generation || !v3Identifier(e.ID) || e.Time == nil || *e.Time < 0 || (seq == 1) != (e.Kind == "session_started") {
			return h, ErrInvalidSessionFormat
		}
		switch {
		case replacement != nil && e.Kind == "state_replacement_chunk":
			err = replacement.appendChunk(e.Payload)
		case replacement != nil && e.Kind == "state_replacement_committed":
			err = replacement.commit(&h, e)
			replacement = nil
		case replacement != nil:
			return h, ErrInvalidSessionFormat
		case e.Kind == "state_replacement_started":
			replacement, err = startV3Replacement(e, h.Updated)
		default:
			err = h.applyV3Frame(e)
		}
		if err != nil {
			return h, err
		}
		h.Updated, last = *e.Time, e.ID
	}
	if err := scanner.Err(); err != nil {
		return h, err
	}
	if replacement != nil || consumed != length || seq != through || event != "" && last != event {
		return h, ErrInvalidSessionFormat
	}
	return h, nil
}

type v3Preferences struct {
	Provider   legacyProvider
	Model      string
	Effort     string
	Fast       *bool  `json:"fast_mode"`
	Ultra      *bool  `json:"ultrafast_mode"`
	Connection string `json:"connection_id"`
	ModelID    string `json:"model_id"`
}

func (h *legacyHeader) applyV3Preferences(p v3Preferences, initial bool) error {
	if p.Connection != "" || p.ModelID != "" {
		if !initial || p.Connection != "vercel" || p.ModelID == "" || p.Model != "" || p.Provider != "" {
			return ErrInvalidSessionFormat
		}
		p.Provider, p.Model = "gateway", p.ModelID
	}
	if initial && (p.Model == "" || p.Fast == nil || p.Effort == "") {
		return ErrInvalidSessionFormat
	}
	if p.Provider != "" {
		h.Provider = p.Provider
	}
	if p.Model != "" {
		if !model.ValidModelID(p.Model) {
			return ErrInvalidSessionFormat
		}
		h.Model = p.Model
	}
	if p.Effort != "" {
		if _, err := model.ParseEffort(p.Effort); err != nil {
			return ErrInvalidSessionFormat
		}
		h.Effort = p.Effort
	}
	if p.Fast != nil {
		h.Fast = p.Fast
	}
	if p.Ultra != nil {
		h.Ultrafast = p.Ultra
	}
	return nil
}

func (h *legacyHeader) applyV3Frame(e v3Frame) error {
	switch e.Kind {
	case "session_started":
		var p struct {
			ID          string
			Created     *int64 `json:"created_at_ms"`
			Origin      string `json:"origin_workspace_root"`
			Workspace   string `json:"workspace_root"`
			Language    string `json:"conversation_language"`
			Preferences v3Preferences
			Usage       json.RawMessage
			Child       *bool `json:"subagent_child"`
		}
		if v3Decode(e.Payload, &p) != nil || p.ID != h.ID || p.Created == nil || *p.Created < 0 || !filepath.IsAbs(p.Origin) || !filepath.IsAbs(p.Workspace) || !v3Language(p.Language) || p.Child != nil && !*p.Child {
			return ErrInvalidSessionFormat
		}
		h.Created, h.Origin, h.Workspace, h.Language, h.Child = *p.Created, p.Origin, p.Workspace, p.Language, p.Child != nil
		return h.applyV3Preferences(p.Preferences, true)
	case "preferences_changed":
		var p v3Preferences
		if v3Decode(e.Payload, &p) != nil || p == (v3Preferences{}) {
			return ErrInvalidSessionFormat
		}
		return h.applyV3Preferences(p, false)
	case "workspace_rebound":
		var p struct {
			Previous string `json:"previous_workspace_root"`
			Current  string `json:"workspace_root"`
		}
		if v3Decode(e.Payload, &p) != nil || p.Previous != h.Workspace || !filepath.IsAbs(p.Current) || p.Current == p.Previous {
			return ErrInvalidSessionFormat
		}
		h.Workspace = p.Current
	case "history_turn_committed":
		var p struct {
			Language string `json:"conversation_language"`
			Input    *int64 `json:"total_input_tokens"`
			Output   *int64 `json:"total_output_tokens"`
			Turn     json.RawMessage
			Work     json.RawMessage `json:"work_id"`
		}
		if v3Decode(e.Payload, &p) != nil || !v3Language(p.Language) || p.Input == nil || *p.Input < 0 || p.Output == nil || *p.Output < 0 || len(p.Turn) == 0 {
			return ErrInvalidSessionFormat
		}
		raw, err := associateV3Work(p.Turn, p.Work)
		if err != nil {
			return err
		}
		h.History = append(h.History, raw)
		h.archivedRecovery = nil
		h.Language, h.TotalInput, h.TotalOutput = p.Language, p.Input, p.Output
	case "usage_checkpointed":
		var p struct{ Usage json.RawMessage }
		if v3Decode(e.Payload, &p) != nil || p.Usage == nil {
			return ErrInvalidSessionFormat
		}
	case "recovery_checkpoint_set":
		var p struct{ Checkpoint json.RawMessage }
		if v3Decode(e.Payload, &p) != nil || p.Checkpoint == nil || string(p.Checkpoint) == "null" {
			return ErrInvalidSessionFormat
		}
		return h.setV3Recovery(p.Checkpoint)
	case "recovery_checkpoint_cleared":
		h.archivedRecovery = nil
		var p struct{}
		return v3Decode(e.Payload, &p)
	default:
		return ErrUnsupportedVersion
	}
	return nil
}

func v3Language(s string) bool {
	return len(s) > 0 && len(s) <= 24 && strings.Trim(s, " \t\r\n") == s && strings.IndexFunc(s, func(r rune) bool { return r < 32 || r == 127 }) < 0
}

func associateV3Work(turn, work json.RawMessage) (json.RawMessage, error) {
	var t struct {
		Kind string
		User struct {
			Work json.RawMessage `json:"work_id"`
		}
	}
	if json.Unmarshal(turn, &t) != nil {
		return nil, ErrInvalidSessionFormat
	}
	if work == nil && t.User.Work == nil {
		return turn, nil
	}
	var id string
	if t.Kind == "compacted_summary" || json.Unmarshal(work, &id) != nil || id == "" || !validFXWorkID(id) {
		return nil, ErrInvalidSessionFormat
	}
	if t.User.Work != nil {
		var prior string
		if json.Unmarshal(t.User.Work, &prior) != nil || prior != id {
			return nil, ErrInvalidSessionFormat
		}
		return turn, nil
	}
	var fields, user map[string]json.RawMessage
	if json.Unmarshal(turn, &fields) != nil || json.Unmarshal(fields["user"], &user) != nil || user == nil {
		return nil, ErrInvalidSessionFormat
	}
	user["work_id"] = work
	fields["user"], _ = json.Marshal(user)
	return json.Marshal(fields)
}

// Schema 3 archives checkpoints with the retired route identity as interrupted
// turns. Conversion drops continuable retry state, as fx does.
func (h *legacyHeader) setV3Recovery(raw json.RawMessage) error {
	h.archivedRecovery = nil
	if raw == nil || string(raw) == "null" {
		return nil
	}
	r, err := parseLegacyRecovery(raw, recoveryValidatedSnapshot)
	if err != nil {
		return err
	}
	if err := r.replay(0, "", func(int64, string, json.RawMessage) error { return nil }); err != nil {
		return err
	}
	if r.historyOnly {
		r.archivedV3 = true
		h.archivedRecovery = r
	}
	return nil
}
