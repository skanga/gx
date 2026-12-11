package session

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"gx/internal/jsonwire"
	"gx/internal/model"
)

type legacyRecovery struct {
	historyOnly bool
	archivedV3  bool
	user        map[string]json.RawMessage
	partial     string
	execution   recoveryExecution
}

type recoveryExecution struct {
	Version int `json:"schema_version"`
	Steps   []struct {
		Assistant json.RawMessage
		Replay    json.RawMessage   `json:"provider_replay"`
		Calls     []json.RawMessage `json:"tool_calls"`
		Results   []json.RawMessage `json:"tool_results"`
	} `json:"tool_steps"`
	Steering []json.RawMessage
	Files    []FileEvidence
	Summary  json.RawMessage `json:"turn_summary"`
	Notes    []struct {
		Text    json.RawMessage
		After   *int `json:"after_tool_step_count"`
		Sources []struct {
			Path  string
			Stamp *uint64
		}
	} `json:"context_notes"`
	Runtime      []*string       `json:"runtime_context"`
	Menu         json.RawMessage `json:"toolbox_menu"`
	Noted        json.RawMessage `json:"toolbox_noted"`
	Effort       *string         `json:"turn_effort"`
	EffortUpdate *string         `json:"effort_update"`
}

type legacyCheckpointReadError struct {
	code string
	err  error
}

func (e legacyCheckpointReadError) Error() string {
	return "recovery.json can't be read (" + e.code + ")"
}
func (e legacyCheckpointReadError) Unwrap() error { return e.err }

func readLegacyRecovery(dir string, seq uint64) (*legacyRecovery, error) {
	f, err := openSnapshotFile(filepath.Join(dir, "recovery.json"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if errors.Is(err, ErrUnsafeRecoveryPath) {
		return nil, legacyCheckpointReadError{"SessionPathUnsafe", err}
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	const limit = (64 << 20) + 128
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > limit {
		return nil, legacyCheckpointReadError{"InvalidSessionFormat", ErrInvalidSessionFormat}
	}
	invalid := legacyCheckpointReadError{"InvalidRecoveryCheckpoint", ErrInvalidSessionFormat}
	var fields map[string]json.RawMessage
	if !jsonwire.Valid(data) || !jsonwire.ValidWithinDepth(string(data), 256) || json.Unmarshal(data, &fields) != nil || len(fields) != 2 || fields["checkpoint"] == nil {
		return nil, invalid
	}
	// The journal sequence fits in an int64. fx also accepts quoted and
	// whole-valued decimal numbers here, as it does in the session header.
	saved, err := legacyTimestamp(fields["conversation_seq"])
	if err != nil || saved < 0 || uint64(saved) > seq {
		return nil, invalid
	}
	if uint64(saved) < seq {
		return nil, nil
	}
	checkpoint, err := parseLegacyRecovery(fields["checkpoint"], recoveryHistoryFile)
	if err != nil {
		return nil, legacyCheckpointReadError{"InvalidRecoveryCheckpoint", err}
	}
	return checkpoint, nil
}

func recoveryText(raw json.RawMessage) (string, error) {
	if len(raw) > 0 && raw[0] == '"' {
		var s string
		err := json.Unmarshal(raw, &s)
		return s, err
	}
	var b struct {
		Encoding string
		Data     *string
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&b) != nil || b.Encoding != "base64" || b.Data == nil {
		return "", ErrInvalidSessionFormat
	}
	value, err := base64.StdEncoding.Strict().DecodeString(*b.Data)
	if err != nil || !utf8.Valid(value) {
		return "", ErrInvalidSessionFormat
	}
	return string(value), nil
}

// Standalone recovery.json contributes history only. fx validates its saved
// fields but discards its retry budget and authority when importing the turn.
type recoveryDecodeMode uint8

const (
	recoveryHistoryFile recoveryDecodeMode = iota
	recoveryValidatedSnapshot
)

func (mode recoveryDecodeMode) text(raw json.RawMessage) (string, error) {
	if mode == recoveryHistoryFile {
		var text jsonwire.DurableText
		err := json.Unmarshal(raw, &text)
		return string(text), err
	}
	return recoveryText(raw)
}

func (mode recoveryDecodeMode) validModel(raw json.RawMessage) bool {
	name, err := mode.text(raw)
	return err == nil && (mode == recoveryHistoryFile || model.ValidModelID(name))
}

func parseLegacyRecovery(raw json.RawMessage, mode recoveryDecodeMode) (*legacyRecovery, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return nil, ErrInvalidSessionFormat
	}
	var version uint64
	if json.Unmarshal(fields["version"], &version) != nil {
		return nil, ErrInvalidSessionFormat
	}
	var budget struct {
		Turn     *uint64 `json:"turn_id"`
		Max      *uint64 `json:"max_provider_attempts"`
		Consumed *uint64 `json:"consumed_provider_attempts"`
		Reserved bool    `json:"outstanding_reservation"`
	}
	if json.Unmarshal(raw, &budget) != nil || budget.Turn == nil || budget.Max == nil || budget.Consumed == nil {
		return nil, ErrInvalidSessionFormat
	}
	if mode == recoveryValidatedSnapshot && (*budget.Turn == 0 || *budget.Max == 0 || *budget.Consumed > *budget.Max || budget.Reserved && *budget.Consumed == *budget.Max) {
		return nil, ErrInvalidSessionFormat
	}
	keys := "version turn_id user assistant_source execution cause action tool_state requested_fast_mode fast_mode max_provider_attempts consumed_provider_attempts outstanding_reservation"
	for _, key := range []string{"requested_fast_mode", "fast_mode", "outstanding_reservation"} {
		if v := string(fields[key]); v != "true" && v != "false" {
			return nil, ErrInvalidSessionFormat
		}
	}
	if fields["ultrafast_mode"] != nil || fields["requested_ultrafast_mode"] != nil {
		if version != 2 || fields["route_identity"] != nil {
			return nil, ErrInvalidSessionFormat
		}
		keys += " ultrafast_mode requested_ultrafast_mode"
		for _, key := range []string{"ultrafast_mode", "requested_ultrafast_mode"} {
			if v := string(fields[key]); v != "true" && v != "false" {
				return nil, ErrInvalidSessionFormat
			}
		}
	}
	for key, choices := range map[string]string{"cause": "network_interrupted connectivity_lost system_resumed response_interrupted provider_stream_timeout provider_unavailable rate_limited authentication request_limit_reached compaction_prepared", "action": "retrying_request continuing_response regenerating_tool continuing_after_tool reconciling_tool waiting_for_connectivity checking_liveness paused delivering_response", "tool_state": "none proven_unexecuted confirmed uncertain"} {
		var value string
		if json.Unmarshal(fields[key], &value) != nil || !slices.Contains(strings.Fields(choices), value) {
			return nil, ErrInvalidSessionFormat
		}
	}
	// The authority describes the old request. Its credentials and retry state
	// never enter the resumed conversation or select a new connection.
	switch {
	case fields["route_identity"] != nil:
		keys += " route_identity route_model delivery"
		if !validLegacyRoute(fields["route_identity"], version) || (string(fields["delivery"]) != `"possibly_sent"` && string(fields["delivery"]) != `"definitely_unsent"`) {
			return nil, ErrInvalidSessionFormat
		}
		if !mode.validModel(fields["route_model"]) {
			return nil, ErrInvalidSessionFormat
		}
	case version == 1:
		keys += " route_model"
		if !mode.validModel(fields["route_model"]) {
			return nil, ErrInvalidSessionFormat
		}
		if raw := fields["route_provider"]; raw != nil {
			keys += " route_provider"
			var name string
			if json.Unmarshal(raw, &name) != nil || !legacyProviderName.MatchString(name) {
				return nil, ErrInvalidSessionFormat
			}
		}
	case version == 2:
		keys += " authority"
		var auth map[string]json.RawMessage
		if json.Unmarshal(fields["authority"], &auth) != nil || len(auth) != 4 {
			return nil, ErrInvalidSessionFormat
		}
		var provider legacyProvider
		if json.Unmarshal(auth["provider"], &provider) != nil || mode == recoveryHistoryFile && provider == "chat" {
			return nil, ErrInvalidSessionFormat
		}
		if !mode.validModel(auth["model"]) {
			return nil, ErrInvalidSessionFormat
		}
		var source, identity *string
		if json.Unmarshal(auth["credential_source"], &source) != nil || json.Unmarshal(auth["credential_identity"], &identity) != nil {
			return nil, ErrInvalidSessionFormat
		}
		if source != nil && !provider.acceptsRecoverySource(*source, mode) {
			return nil, ErrInvalidSessionFormat
		}
		if identity != nil {
			digest, err := hex.DecodeString(*identity)
			if source == nil || err != nil || len(digest) != 32 || hex.EncodeToString(digest) != *identity {
				return nil, ErrInvalidSessionFormat
			}
		}
	default:
		return nil, ErrUnsupportedVersion
	}
	if !recoveryFields(fields, keys) {
		return nil, ErrInvalidSessionFormat
	}
	r := legacyRecovery{historyOnly: fields["route_identity"] != nil}
	partial, err := mode.text(fields["assistant_source"])
	if err != nil {
		return nil, ErrInvalidSessionFormat
	}
	r.partial = partial
	if json.Unmarshal(fields["user"], &r.user) != nil {
		return nil, ErrInvalidSessionFormat
	}
	userKeys := "text images"
	if id := r.user["work_id"]; id != nil {
		userKeys += " work_id"
		var work string
		if json.Unmarshal(id, &work) != nil || work == "" || !validFXWorkID(work) {
			return nil, ErrInvalidSessionFormat
		}
	}
	if !recoveryFields(r.user, userKeys) {
		return nil, ErrInvalidSessionFormat
	}
	var prompt jsonwire.DurableText
	if json.Unmarshal(r.user["text"], &prompt) != nil {
		return nil, ErrInvalidSessionFormat
	}
	if images := r.user["images"]; len(images) == 0 || images[0] != '[' {
		return nil, ErrInvalidSessionFormat
	}
	if err := r.execution.decode(fields["execution"]); err != nil {
		return nil, err
	}
	return &r, nil
}

func (x *recoveryExecution) decode(raw json.RawMessage) error {
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(x) != nil || x.Version < 1 || x.Version > 14 || x.Steps == nil || x.Files == nil {
		return ErrInvalidSessionFormat
	}
	var execution map[string]json.RawMessage
	if json.Unmarshal(raw, &execution) != nil {
		return ErrInvalidSessionFormat
	}
	keys := "schema_version tool_steps files"
	if x.Version >= 5 {
		keys += " turn_summary"
	}
	if x.Version >= 6 {
		keys += " steering"
		if x.Steering == nil {
			return ErrInvalidSessionFormat
		}
	}
	if x.Version >= 11 {
		keys += " context_notes"
		if x.Notes == nil {
			return ErrInvalidSessionFormat
		}
	}
	if x.Version >= 12 {
		keys += " runtime_context"
		if x.Runtime != nil {
			if len(x.Runtime) == 0 || slices.Contains(x.Runtime, nil) {
				return ErrInvalidSessionFormat
			}
		}
	}
	if x.Version >= 13 {
		keys += " toolbox_menu toolbox_noted"
		var noted *model.ToolboxNoted
		if _, err := readToolboxMenu(x.Menu); err != nil || readToolboxRecord(x.Noted, "entries_hash compaction_count", &noted) != nil {
			return ErrInvalidSessionFormat
		}
	}
	if x.Version == 14 {
		keys += " turn_effort effort_update"
		if x.Effort == nil && x.EffortUpdate == nil {
			return ErrInvalidSessionFormat
		}
	}
	if !recoveryFields(execution, keys) {
		return ErrInvalidSessionFormat
	}
	return nil
}

func recoveryFields(fields map[string]json.RawMessage, keys string) bool {
	names := strings.Fields(keys)
	if len(fields) != len(names) {
		return false
	}
	for _, name := range names {
		if fields[name] == nil {
			return false
		}
	}
	return true
}

func validLegacyRoute(raw json.RawMessage, version uint64) bool {
	keys := "connection_id adapter_kind permission_review_model_id"
	switch version {
	case 2:
	case 3:
		keys += " vision_model_id subagent_model_id"
	case 4:
		keys += " vision_model_id subagent_model_id version endpoint protocol credential_ref"
	default:
		return false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil || !recoveryFields(fields, keys) {
		return false
	}
	text := make(map[string]string)
	for name, value := range fields {
		if name == "version" {
			if string(value) != "1" {
				return false
			}
			continue
		}
		var s string
		if value[0] != '"' || json.Unmarshal(value, &s) != nil || len(s) > 4096 {
			return false
		}
		text[name] = s
	}
	return text["connection_id"] == "vercel" && text["adapter_kind"] == "vercel_ai_gateway" && (version != 4 || text["protocol"] == "vercel_ai_gateway")
}

func (p legacyProvider) acceptsRecoverySource(source string, mode recoveryDecodeMode) bool {
	switch source {
	case "host_managed":
		return true
	case "vercel_oidc_token", "ai_gateway_api_key", "fx_login", "stored_key":
		return mode == recoveryHistoryFile || p == "gateway"
	case "chatgpt_subscription":
		return mode == recoveryHistoryFile || p == "codex"
	case "google_subscription", "gemini_api_key":
		return mode == recoveryHistoryFile || p == "google"
	case "grok_subscription":
		return mode == recoveryHistoryFile || p == "grok"
	case "configured":
		return mode == recoveryHistoryFile || (p != "gateway" && p != "codex" && p != "google" && p != "grok")
	default:
		return false
	}
}
