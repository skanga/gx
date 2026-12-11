package session

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
)

type v3Manifest struct {
	Version     int    `json:"schema_version"`
	Format      string `json:"storage_format"`
	ID          string
	Authority   string  `json:"authority_id"`
	Generation  string  `json:"log_generation"`
	Created     int64   `json:"created_at_ms"`
	Updated     int64   `json:"updated_at_ms"`
	Origin      string  `json:"origin_workspace_root"`
	Workspace   string  `json:"workspace_root"`
	Language    string  `json:"conversation_language"`
	Turns       uint64  `json:"history_len"`
	Input       uint64  `json:"total_input_tokens"`
	Output      uint64  `json:"total_output_tokens"`
	Seq         uint64  `json:"last_event_seq"`
	Bytes       int64   `json:"event_log_bytes"`
	Fingerprint string  `json:"event_log_stat_fingerprint"`
	BaseSeq     uint64  `json:"generation_base_seq"`
	BaseBytes   int64   `json:"generation_base_bytes"`
	Checkpoint  *uint64 `json:"checkpoint_seq"`
	Hash        *string `json:"checkpoint_sha256"`
	Preferences v3Preferences
}

func validManifestDigest(s string) bool {
	raw, err := hex.DecodeString(s)
	return err == nil && len(raw) == 32 && hex.EncodeToString(raw) == s
}

func (m v3Manifest) matches(h legacyHeader) bool {
	var expected legacyHeader
	if expected.applyV3Preferences(m.Preferences, true) != nil {
		return false
	}
	provider := func(p legacyProvider) legacyProvider {
		if p == "" {
			return "gateway"
		}
		return p
	}
	flag := func(p *bool) bool { return p != nil && *p }
	count := func(p *int64) uint64 {
		if p == nil {
			return 0
		}
		return uint64(*p)
	}
	return m.Created == h.Created && m.Updated == h.Updated && m.Origin == h.Origin && m.Workspace == h.Workspace &&
		m.Language == h.Language && m.Turns == uint64(len(h.History)) && m.Input == count(h.TotalInput) && m.Output == count(h.TotalOutput) &&
		expected.Model == h.Model && provider(expected.Provider) == provider(h.Provider) && expected.Effort == h.Effort &&
		flag(expected.Fast) == flag(h.Fast) && flag(expected.Ultrafast) == flag(h.Ultrafast)
}

// A damaged commit record can be bypassed only for recovery. Replay exactly
// the manifest's generation, byte length and sequence, then verify its state.
func recoverV3Manifest(dir, id string) (legacyHeader, error) {
	var empty legacyHeader
	if err := validateV3Authority(dir, id); err != nil {
		return empty, err
	}
	f, err := openSnapshotFile(filepath.Join(dir, "session.json"))
	if err != nil {
		return empty, err
	}
	defer f.Close()
	const limit = 64 << 10
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return empty, err
	}
	var fields map[string]json.RawMessage
	var m v3Manifest
	if len(data) > limit || v3Decode(data, &m) != nil || json.Unmarshal(data, &fields) != nil || !recoveryFields(fields, "schema_version storage_format id authority_id log_generation created_at_ms updated_at_ms origin_workspace_root workspace_root conversation_language history_len total_input_tokens total_output_tokens last_event_seq event_log_bytes event_log_stat_fingerprint generation_base_seq generation_base_bytes checkpoint_seq checkpoint_sha256 preferences") {
		return empty, ErrRecoveryBoundary
	}
	for key, raw := range fields {
		if key != "checkpoint_seq" && key != "checkpoint_sha256" && string(raw) == "null" {
			return empty, ErrRecoveryBoundary
		}
	}
	var prefs map[string]json.RawMessage
	if json.Unmarshal(fields["preferences"], &prefs) != nil {
		return empty, ErrRecoveryBoundary
	}
	if !validSavedPreferenceFields(prefs) {
		return empty, ErrRecoveryBoundary
	}
	if m.Version > 4 {
		return empty, ErrUnsupportedVersion
	}
	if m.Version != 3 || m.Format != "event_log_v1" || m.ID != id || !v3Identifier(m.Authority) || !v3Identifier(m.Generation) ||
		!validManifestDigest(m.Fingerprint) || m.BaseBytes <= 0 || m.BaseBytes > m.Bytes || m.BaseSeq == 0 || m.BaseSeq > m.Seq ||
		(m.Checkpoint == nil) != (m.Hash == nil) || m.Checkpoint != nil && (*m.Checkpoint == 0 || *m.Checkpoint > m.Seq || !validManifestDigest(*m.Hash)) {
		return empty, ErrRecoveryBoundary
	}
	journal, err := openSnapshotFile(filepath.Join(dir, "events.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return empty, ErrRecoveryBoundary
	}
	if err != nil {
		return empty, err
	}
	defer journal.Close()
	h, err := replayV3Prefix(journal, legacyHeader{ID: id, Version: 3, generation: m.Generation}, m.Bytes, m.Seq, "")
	if err != nil || !m.matches(h) {
		return empty, ErrRecoveryBoundary
	}
	return h, nil
}

func validSavedPreferenceFields(prefs map[string]json.RawMessage) bool {
	keys := "model effort fast_mode"
	if prefs["connection_id"] != nil || prefs["model_id"] != nil {
		keys = "connection_id model_id effort fast_mode"
	} else if prefs["provider"] != nil {
		keys += " provider"
	}
	if prefs["ultrafast_mode"] != nil {
		keys += " ultrafast_mode"
	}
	if !recoveryFields(prefs, keys) {
		return false
	}
	for _, raw := range prefs {
		if string(raw) == "null" {
			return false
		}
	}
	return true
}
