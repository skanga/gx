package session

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
)

const v3ChunkSize = 4 << 20

type v3ReplacementHeader struct {
	ID     string `json:"replacement_id"`
	Bytes  int64  `json:"encoded_bytes"`
	SHA    string `json:"sha256"`
	Chunks int64  `json:"chunk_count"`
}

type v3Replacement struct {
	v3ReplacementHeader
	started int64
	reason  string
	count   int64
	body    bytes.Buffer
}

func v3Digest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func startV3Replacement(e v3Frame, previous int64) (*v3Replacement, error) {
	var p struct {
		v3ReplacementHeader
		Reason string
	}
	if v3Decode(e.Payload, &p) != nil || !v3Identifier(p.ID) || len(p.SHA) != 64 || p.Bytes <= 0 || p.Chunks != (p.Bytes-1)/v3ChunkSize+1 {
		return nil, ErrInvalidSessionFormat
	}
	switch p.Reason {
	case "compaction", "recovery", "migration", "log_compaction":
	default:
		return nil, ErrInvalidSessionFormat
	}
	return &v3Replacement{v3ReplacementHeader: p.v3ReplacementHeader, reason: p.Reason, started: previous}, nil
}

func (r *v3Replacement) appendChunk(raw json.RawMessage) error {
	var c struct {
		ID     string `json:"replacement_id"`
		Index  *int64 `json:"chunk_index"`
		Bytes  int64  `json:"raw_bytes"`
		SHA    string `json:"chunk_sha256"`
		Base64 string
	}
	want := min(int64(v3ChunkSize), r.Bytes-int64(r.body.Len()))
	if v3Decode(raw, &c) != nil || r.count >= r.Chunks || c.ID != r.ID || c.Index == nil || *c.Index != r.count || c.Bytes != want || len(c.Base64) != base64.StdEncoding.EncodedLen(int(want)) {
		return ErrInvalidSessionFormat
	}
	b, err := base64.StdEncoding.Strict().DecodeString(c.Base64)
	if err != nil || int64(len(b)) != want || v3Digest(b) != c.SHA {
		return ErrInvalidSessionFormat
	}
	r.body.Write(b)
	r.count++
	return nil
}

func (r *v3Replacement) commit(h *legacyHeader, e v3Frame) error {
	var c v3ReplacementHeader
	if v3Decode(e.Payload, &c) != nil || c != r.v3ReplacementHeader || r.count != r.Chunks || v3Digest(r.body.Bytes()) != r.SHA || r.reason == "log_compaction" && *e.Time != r.started {
		return ErrInvalidSessionFormat
	}
	var p struct {
		ID          string
		Origin      string `json:"origin_workspace_root"`
		Workspace   string `json:"workspace_root"`
		Created     *int64 `json:"created_at_ms"`
		Updated     *int64 `json:"updated_at_ms"`
		Language    string `json:"conversation_language"`
		Preferences v3Preferences
		History     []json.RawMessage
		Input       *int64          `json:"total_input_tokens"`
		Output      *int64          `json:"total_output_tokens"`
		Start       int             `json:"context_history_start"`
		Child       bool            `json:"subagent_child"`
		Recovery    json.RawMessage `json:"recovery_checkpoint"`
		Usage       json.RawMessage
	}
	if err := v3Decode(r.body.Bytes(), &p); err != nil {
		return err
	}
	if p.ID != h.ID || p.Origin != h.Origin || p.Workspace != h.Workspace || p.Created == nil || *p.Created != h.Created || p.Updated == nil || *p.Updated != *e.Time || !v3Language(p.Language) || p.History == nil || p.Input == nil || *p.Input < 0 || p.Output == nil || *p.Output < 0 || p.Start < 0 || p.Start > len(p.History) {
		return ErrInvalidSessionFormat
	}
	if p.Recovery != nil && string(p.Recovery) != "null" {
		return ErrUnsupportedVersion
	}
	// Inline replay derives the context boundary from the last summary.
	lastSummary := 0
	for i, raw := range p.History {
		var turn struct{ Kind string }
		if json.Unmarshal(raw, &turn) != nil {
			return ErrInvalidSessionFormat
		}
		if turn.Kind == "compacted_summary" {
			lastSummary = i
		}
	}
	if p.Start != lastSummary {
		return ErrUnsupportedVersion
	}
	h.Provider, h.Ultrafast = "", nil
	if err := h.applyV3Preferences(p.Preferences, true); err != nil {
		return err
	}
	h.History, h.Language, h.TotalInput, h.TotalOutput, h.Child = p.History, p.Language, p.Input, p.Output, p.Child
	return nil
}
