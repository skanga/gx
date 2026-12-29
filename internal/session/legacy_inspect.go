package session

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"gx/internal/jsonwire"
	"gx/internal/model"
	"gx/internal/safepath"
)

type legacyHeader struct {
	archivedRecovery *legacyRecovery
	generation       string
	History          []json.RawMessage `json:"history,omitempty"`
	HistoryLen       *int              `json:"history_len,omitempty"`
	TotalInput       *int64            `json:"total_input_tokens,omitempty"`
	TotalOutput      *int64            `json:"total_output_tokens,omitempty"`
	Ultrafast        *bool             `json:"ultrafast_mode"`
	Provider         legacyProvider    `json:"provider,omitempty"`
	Model            string            `json:"model"`
	Effort           string            `json:"effort"`
	Fast             *bool             `json:"fast_mode"`
	Version          int               `json:"schema_version"`
	ID               string            `json:"id"`
	Child            bool              `json:"subagent_child"`
	Created          int64             `json:"created_at_ms"`
	Updated          int64             `json:"updated_at_ms"`
	Language         string            `json:"conversation_language"`
	Workspace        string            `json:"workspace_root"`
	Origin           string            `json:"origin_workspace_root"`
	Title            string            `json:"title"`
}

type legacyProvider string

var legacyProviderName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_-]{0,63}$`)

// fx saves built-ins by name and configured providers by name and binding.
// Validate the wire shape before converting it to a gx connection key.
func (p *legacyProvider) UnmarshalJSON(raw []byte) error {
	var name string
	if json.Unmarshal(raw, &name) == nil {
		switch name = strings.ToLower(name); name {
		case "gateway", "google", "codex", "grok", "chat":
			*p = legacyProvider(name)
			return nil
		}
		return ErrInvalidSessionFormat
	}
	var fields map[string]json.RawMessage
	var digest string
	if json.Unmarshal(raw, &fields) != nil || len(fields) != 2 {
		return ErrInvalidSessionFormat
	}
	if json.Unmarshal(fields["name"], &name) != nil || !legacyProviderName.MatchString(name) {
		return ErrInvalidSessionFormat
	}
	if json.Unmarshal(fields["binding"], &digest) != nil || len(digest) != 64 {
		return ErrInvalidSessionFormat
	}
	switch strings.ToLower(name) {
	case "gateway", "codex", "grok":
		return ErrInvalidSessionFormat
	}
	if _, err := hex.DecodeString(digest); err != nil {
		return ErrInvalidSessionFormat
	}
	*p = legacyProvider(name + ":fx-v1:" + strings.ToLower(digest))
	return nil
}

type legacyFormatError string

func (e legacyFormatError) Error() string { return string(e) }
func (e legacyFormatError) Unwrap() error { return ErrInvalidSessionFormat }

// LegacyReadError identifies a damaged legacy file during session inspection.
// The original error remains available for classification by callers.
type LegacyReadError struct {
	id     string
	reason legacyFormatError
}

func (e *LegacyReadError) Error() string {
	return fmt.Sprintf("session %s can't be read: %s; run `gx doctor`", e.id, e.reason)
}

func (e *LegacyReadError) Unwrap() error { return e.reason }

func legacyReadError(id string, err error) error {
	var reason legacyFormatError
	switch {
	case errors.As(err, &reason):
		if reason == errInvalidLegacyMarker {
			reason = errInvalidLegacyMetadata
		}
	case err == ErrInvalidSessionFormat:
		reason = "session.json can't be read in any format this fx knows (InvalidSessionFormat)"
	default:
		return err
	}
	return &LegacyReadError{id, reason}
}

const errInvalidLegacyMarker = legacyFormatError("its subagent marker can't be read (InvalidSessionFormat)")
const errInvalidLegacyMetadata = legacyFormatError("session.json InvalidSessionMetadata")

var legacyExponent = regexp.MustCompile(`^[+-]?[0-9](?:_?[0-9])*$`)

// The v4 reader in fx accepts quoted numbers and coerces whole-valued
// floats using binary128 precision. Keep plain integer dates exact.
func legacyTimestamp(raw json.RawMessage) (int64, error) {
	n, err := legacyInteger(raw, false)
	return int64(n), err
}

func legacyInteger(raw json.RawMessage, unsignedValue bool) (uint64, error) {
	text := string(raw)
	if len(raw) > 0 && raw[0] == '"' {
		if err := json.Unmarshal(raw, &text); err != nil {
			return 0, errInvalidLegacyMetadata
		}
	}
	if !strings.ContainsAny(text, ".eE") {
		digits := strings.TrimLeft(text, "+-")
		if strings.HasPrefix(digits, "_") || strings.HasSuffix(digits, "_") {
			return 0, errInvalidLegacyMetadata
		}
		text = strings.ReplaceAll(text, "_", "")
		if unsignedValue {
			n, err := strconv.ParseUint(strings.TrimPrefix(text, "+"), 10, 64)
			if err != nil {
				return 0, errInvalidLegacyMetadata
			}
			return n, nil
		}
		n, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return 0, errInvalidLegacyMetadata
		}
		return uint64(n), nil
	}
	unsigned := strings.TrimLeft(text, "+-")
	marker := "eE"
	switch {
	case strings.HasPrefix(unsigned, "0x") || strings.HasPrefix(unsigned, "0X"):
		if strings.HasPrefix(unsigned[2:], "_") {
			return 0, errInvalidLegacyMetadata
		}
		marker = "pP"
	case strings.HasPrefix(unsigned, "0b"), strings.HasPrefix(unsigned, "0B"),
		strings.HasPrefix(unsigned, "0o"), strings.HasPrefix(unsigned, "0O"), strings.ContainsAny(text, "pP"):
		return 0, errInvalidLegacyMetadata
	}
	if at := strings.IndexAny(text, marker); at >= 0 {
		exponent := text[at+1:]
		if !legacyExponent.MatchString(exponent) {
			return 0, errInvalidLegacyMetadata
		}
		// Anything beyond this bound overflows or underflows binary128
		// even when every digit in the mantissa offsets the exponent.
		exp, _ := strconv.ParseInt(strings.ReplaceAll(exponent, "_", ""), 10, 64)
		bound := int64(len(text))*4 + 20000
		if exp > bound || exp < -bound {
			text = text[:at+1] + strconv.FormatInt(max(-bound, min(exp, bound)), 10)
		}
	}
	f, _, err := big.ParseFloat(text, 0, 113, big.ToNearestEven)
	if err != nil {
		return 0, errInvalidLegacyMetadata
	}
	// Half of the smallest binary128 subnormal rounds to zero.
	if f.MantExp(nil) < -16494 || f.MantExp(nil) == -16494 && f.MinPrec() == 1 {
		return 0, nil
	}
	if unsignedValue {
		if !f.IsInt() {
			return 0, errInvalidLegacyMetadata
		}
		n, accuracy := f.Uint64()
		if accuracy != big.Exact {
			return 0, errInvalidLegacyMetadata
		}
		return n, nil
	}
	n, accuracy := f.Int64()
	if accuracy != big.Exact {
		return 0, errInvalidLegacyMetadata
	}
	return uint64(n), nil
}

var ErrSessionUpdating = errors.New("saved session has an unfinished update")

func hasPendingAuthority(dir string) (bool, error) {
	_, err := os.Lstat(filepath.Join(dir, "authority.pending.json"))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	return err == nil, err
}

func readLegacyHeader(dir, id string) (legacyHeader, error) {
	return readLegacyMemberHeader(dir, id, false)
}

func readLegacyMemberHeader(dir, id string, rootsOnly bool) (legacyHeader, error) {
	var meta legacyHeader
	if pending, err := hasPendingAuthority(dir); err != nil {
		return meta, err
	} else if pending {
		return meta, ErrSessionUpdating
	}
	if _, err := os.Lstat(filepath.Join(dir, "authority.json")); err == nil {
		return readV3History(dir, id)
	} else if !errors.Is(err, os.ErrNotExist) {
		return meta, err
	}
	header, err := openSnapshotFile(filepath.Join(dir, "session.json"))
	if err != nil {
		return meta, err
	}
	defer header.Close()

	raw, err := io.ReadAll(header)
	if err != nil {
		return meta, err
	}
	return decodeLegacyHeader(raw, id, rootsOnly)
}

func decodeLegacyHeader(raw []byte, id string, rootsOnly bool) (legacyHeader, error) {
	var meta legacyHeader
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		var syntax *json.SyntaxError
		if errors.As(err, &syntax) {
			return meta, legacyFormatError("session.json is not valid JSON")
		}
		return meta, ErrInvalidSessionFormat
	}
	number, err := legacyTimestamp(fields["schema_version"])
	if err != nil {
		return meta, ErrInvalidSessionFormat
	}
	switch number {
	case 1, 2, 4:
		meta.Version = int(number)
	case 3:
		// v3 requires its authority file, handled above.
		return meta, ErrInvalidSessionFormat
	default:
		return meta, legacyFormatError("session.json can't be read in any format this fx knows (UnsupportedSessionSchema)")
	}
	wire := struct {
		*legacyHeader
		Version json.RawMessage `json:"schema_version"`
		Created json.RawMessage `json:"created_at_ms"`
		Updated json.RawMessage `json:"updated_at_ms"`
	}{legacyHeader: &meta}
	if meta.Version == 4 {
		if len(raw) > 64*1024 {
			return meta, ErrInvalidSessionFormat
		}
		marker := string(fields["subagent_child"])
		if marker != "true" && marker != "false" {
			return meta, errInvalidLegacyMarker
		}
		if rootsOnly && marker == "true" {
			// A child is imported and validated while processing its parent.
			meta.Child = true
			return meta, nil
		}
		if json.Unmarshal(raw, &wire) != nil || !jsonwire.Valid(raw) || !jsonwire.ValidWithinDepth(string(raw), 3) {
			return meta, errInvalidLegacyMetadata
		}
		if err := validateV4Header(meta, fields); err != nil {
			return meta, err
		}
		if meta.ID != id {
			return meta, legacyFormatError("session.json names another session")
		}
		meta.Created, err = legacyTimestamp(wire.Created)
		if err != nil {
			return meta, err
		}
		meta.Updated, err = legacyTimestamp(wire.Updated)
		if err != nil || meta.Created < 0 || meta.Updated < meta.Created {
			return meta, errInvalidLegacyMetadata
		}
		return meta, nil
	}
	if json.Unmarshal(raw, &wire) != nil || meta.ID != id || meta.Provider != "" && !model.ValidModelID(meta.Model) {
		return meta, ErrInvalidSessionFormat
	}
	if wire.Created != nil && json.Unmarshal(wire.Created, &meta.Created) != nil ||
		wire.Updated != nil && json.Unmarshal(wire.Updated, &meta.Updated) != nil {
		return meta, ErrInvalidSessionFormat
	}
	if meta.History == nil || meta.HistoryLen == nil || *meta.HistoryLen != len(meta.History) {
		return meta, ErrInvalidSessionFormat
	}
	// Inline sessions predate display titles and origin tracking.
	meta.Title = ""
	meta.Origin = meta.Workspace
	return meta, nil
}

// Inspection can encounter archived metadata written on another operating system.
var archivedWindowsRoot = regexp.MustCompile(`^(?:[A-Za-z]:[/\\]|\\\\[^\\/]+\\[^\\/]+(?:\\|$))`)

func archivedAbsolutePath(name string) bool {
	return strings.HasPrefix(name, "/") || archivedWindowsRoot.MatchString(name)
}

func validateV4Header(meta legacyHeader, fields map[string]json.RawMessage) error {
	for key := range fields {
		switch key {
		case "schema_version", "id", "origin_workspace_root", "workspace_root", "created_at_ms", "updated_at_ms",
			"conversation_language", "provider", "model", "effort", "fast_mode", "ultrafast_mode", "subagent_child", "title":
		default:
			return errInvalidLegacyMetadata
		}
	}
	if !sessionIDPattern.MatchString(meta.ID) || meta.ID == "." || meta.ID == ".." ||
		!archivedAbsolutePath(meta.Origin) || !archivedAbsolutePath(meta.Workspace) || !v3Language(meta.Language) {
		return errInvalidLegacyMetadata
	}
	if meta.Provider == "" || meta.Provider == "chat" || !model.ValidModelID(meta.Model) || meta.Fast == nil {
		return errInvalidLegacyMetadata
	}
	if _, err := model.ParseEffort(meta.Effort); err != nil {
		return errInvalidLegacyMetadata
	}
	if title := fields["title"]; title != nil && string(title) != "null" && (len(meta.Title) == 0 || len(meta.Title) > 240) {
		return errInvalidLegacyMetadata
	}
	return nil
}

type legacyInlineTurn struct {
	compacted          *CompactedSummary
	LogPath            *string `json:"log_path"`
	ExpectURL          *bool   `json:"expect_url"`
	URL                *string
	BackgroundRecordID *string `json:"background_record_id"`
	Execution          json.RawMessage
	Kind               string
	User               struct {
		Text   *jsonwire.DurableText
		Images []legacyPromptImage
		Work   *string `json:"work_id"`
	}
	Assistant json.RawMessage
	Call      json.RawMessage `json:"tool_call"`
	Completed []*string       `json:"completed_tool_names"`
	Reason    json.RawMessage `json:"terminal_reason"`
	Origin    json.RawMessage `json:"cancellation_origin"`
}

// fx converts a saved background command into an assistant message on load.
func (t *legacyInlineTurn) restoreBackgroundRecord() error {
	if t.LogPath == nil || t.ExpectURL == nil {
		return ErrInvalidSessionFormat
	}
	if id := t.BackgroundRecordID; id != nil {
		if len(*id) != 32 || strings.ToLower(*id) != *id {
			return ErrInvalidSessionFormat
		}
		if _, err := hex.DecodeString(*id); err != nil {
			return ErrInvalidSessionFormat
		}
	}
	var prefix *string
	if t.Assistant != nil && json.Unmarshal(t.Assistant, &prefix) != nil {
		return ErrInvalidSessionFormat
	}
	var b strings.Builder
	if prefix != nil && *prefix != "" {
		b.WriteString(*prefix)
		if !strings.HasSuffix(*prefix, "\n") {
			b.WriteByte('\n')
		}
	}
	b.WriteString("[Historical command record: fx no longer owns or controls this process")
	if *t.LogPath != "" {
		b.WriteString("; former log=" + *t.LogPath)
	}
	if t.URL != nil {
		b.WriteString("; recorded url=" + *t.URL)
	}
	b.WriteByte(']')
	t.Kind = "assistant"
	t.Assistant, _ = json.Marshal(b.String())
	return nil
}

// The fx converter carries the summary and its two counters into a compaction
// event. Archived root messages and permission feedback are not replayed.
func readInlineSummary(raw json.RawMessage) (*CompactedSummary, error) {
	var saved struct {
		Kind             string
		Summary          *string
		Removed          *int     `json:"removed_turn_count"`
		Count            *int     `json:"compaction_count"`
		RootMessages     []string `json:"root_user_messages"`
		RootComplete     *bool    `json:"root_user_messages_complete"`
		Feedback         []string `json:"permission_feedback"`
		FeedbackComplete *bool    `json:"permission_feedback_complete"`
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.DisallowUnknownFields()
	if d.Decode(&saved) != nil || saved.Summary == nil || saved.Removed == nil || *saved.Removed < 0 || saved.Count == nil || *saved.Count < 0 {
		return nil, ErrInvalidSessionFormat
	}
	return &CompactedSummary{Summary: *saved.Summary, Removed: *saved.Removed, Compactions: *saved.Count}, nil
}

// readInlineTurns translates saved turns into the events used for journal replay.
func (m legacyHeader) readInlineTurns(importing bool, emit legacyEventSink) error {
	turns := make([]legacyInlineTurn, len(m.History))
	for i, raw := range m.History {
		turn := &turns[i]
		var tag struct{ Kind string }
		if json.Unmarshal(raw, &tag) != nil {
			return ErrInvalidSessionFormat
		}
		if tag.Kind == "compacted_summary" {
			summary, err := readInlineSummary(raw)
			if err != nil {
				return err
			}
			turn.compacted = summary
			continue
		}
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(turn); err != nil {
			return ErrUnsupportedVersion
		}
		if m.Version <= 2 && turn.Kind == "interrupted" {
			// Early snapshots could omit all three fields when interrupted
			// before the assistant produced text or called a tool.
			if turn.Assistant == nil {
				turn.Assistant = json.RawMessage("null")
			}
			if turn.Call == nil {
				turn.Call = json.RawMessage("null")
			}
			if turn.Completed == nil {
				turn.Completed = []*string{}
			}
		}
		if turn.Kind == "background_command" {
			if err := turn.restoreBackgroundRecord(); err != nil {
				return err
			}
		} else if turn.LogPath != nil || turn.URL != nil || turn.ExpectURL != nil || turn.BackgroundRecordID != nil {
			return ErrInvalidSessionFormat
		}
		if turn.User.Text == nil || turn.Assistant == nil || m.Version != 3 && !utf8.ValidString(string(*turn.User.Text)) {
			return ErrInvalidSessionFormat
		}
		for _, im := range turn.User.Images {
			if im.Blob != "" {
				return ErrUnsupportedVersion
			}
			if im.Path == nil || im.MediaType == nil || im.ID < 0 {
				return ErrInvalidSessionFormat
			}
		}
	}
	repairInlineImageIDs(turns)
	for i, turn := range turns {
		if turn.compacted != nil {
			data, _ := json.Marshal(turn.compacted)
			if err := emit(0, "legacy_inline_compaction", data); err != nil {
				return err
			}
			continue
		}
		var partial *string
		if json.Unmarshal(turn.Assistant, &partial) != nil {
			return ErrInvalidSessionFormat
		}
		if turn.User.Images == nil {
			turn.User.Images = []legacyPromptImage{}
		}
		if importing && !utf8.ValidString(string(*turn.User.Text)) {
			return invalidPromptError(i + 1)
		}
		payload := map[string]any{"text": *turn.User.Text, "images": turn.User.Images}
		if work := turn.User.Work; work != nil {
			if m.Version != 3 || *work == "" || !validFXWorkID(*work) {
				return ErrInvalidSessionFormat
			}
			payload["work_id"] = *work
		}
		user, _ := json.Marshal(payload)
		if err := emit(0, "user", user); err != nil {
			return err
		}
		files := []FileEvidence{}
		var summary json.RawMessage
		if raw := turn.Execution; len(raw) > 0 && string(raw) != "null" {
			if m.Version == 3 {
				var execution recoveryExecution
				if err := execution.decode(raw); err != nil {
					return err
				}
				if err := execution.replay(0, true, emit); err != nil {
					return err
				}
				files, summary = execution.Files, execution.Summary
			} else {
				var execution inlineExecution
				if err := v3Decode(raw, &execution); err != nil {
					return ErrUnsupportedVersion
				}
				if err := execution.replay(emit); err != nil {
					return err
				}
				var err error
				files, err = execution.fileEvidence()
				if err != nil {
					return err
				}
			}
		}
		switch turn.Kind {
		case "assistant":
			if partial == nil || turn.Call != nil || turn.Completed != nil || turn.Reason != nil || turn.Origin != nil {
				return ErrInvalidSessionFormat
			}
			answer, _ := json.Marshal(map[string]string{"text": *partial})
			if err := emit(0, "assistant", answer); err != nil {
				return err
			}
			done, _ := json.Marshal(map[string]any{"files": files, "turn_summary": summary})
			if err := emit(0, "turn_completed", done); err != nil {
				return err
			}
		case "interrupted":
			if turn.Call == nil || turn.Completed == nil {
				return ErrInvalidSessionFormat
			}
			for _, name := range turn.Completed {
				if name == nil {
					return ErrInvalidSessionFormat
				}
			}
			if string(turn.Call) != "null" {
				var call struct {
					ID             string
					Name           string
					Arguments      *string         `json:"arguments_json"`
					ProviderResult json.RawMessage `json:"provider_result"`
				}
				d := json.NewDecoder(bytes.NewReader(turn.Call))
				d.DisallowUnknownFields()
				if err := d.Decode(&call); err != nil || call.ID == "" || call.Name == "" || call.Arguments == nil || m.Version == 3 && *call.Arguments == "" {
					return ErrInvalidSessionFormat
				}
				var result *string
				if call.ProviderResult != nil && json.Unmarshal(call.ProviderResult, &result) != nil {
					return ErrUnsupportedVersion
				}
				args := *call.Arguments
				if m.Version <= 2 {
					args, _ = savedToolArguments(args, result != nil)
				}
				data, _ := json.Marshal(map[string]any{"call_id": call.ID, "tool_name": call.Name, "arguments_json": args, "provider_result": result})
				if err := emit(0, "tool_call", data); err != nil {
					return err
				}
			}
			var reason string
			if turn.Reason == nil {
				reason = "cancelled"
			} else if json.Unmarshal(turn.Reason, &reason) != nil {
				return ErrInvalidSessionFormat
			}
			if reason != "cancelled" && reason != "failed" {
				return ErrInvalidSessionFormat
			}
			end := map[string]any{"files": files, "turn_summary": summary, "terminal_reason": reason, "completed_tool_names": turn.Completed, "partial_text": partial}
			if turn.Origin != nil {
				var origin string
				if json.Unmarshal(turn.Origin, &origin) != nil || origin != "compaction" && origin != "turn" {
					return ErrInvalidSessionFormat
				}
				end["cancellation_origin"] = origin
			}
			data, _ := json.Marshal(end)
			if err := emit(0, "interrupted", data); err != nil {
				return err
			}
		default:
			return ErrUnsupportedVersion
		}
	}
	if m.archivedRecovery != nil {
		if importing && m.archivedRecovery.user["text"][0] == '{' {
			return invalidPromptError(len(turns) + 1)
		}
		return m.archivedRecovery.replay(0, "", emit)
	}
	return nil
}

// inspectLegacy reads the v1 event log without modifying the old session.
// Each terminal event commits a turn. A pending prompt is absent from history.
func inspectLegacy(root, id string, tail int) (Detail, error) {
	var result Detail
	if !sessionIDPattern.MatchString(id) || strings.HasPrefix(id, ".") || strings.EqualFold(id, "v2") {
		return result, os.ErrNotExist
	}
	base, err := sessionCatalogDir(root)
	if err != nil {
		return result, err
	}
	v2 := filepath.Join(base, "v2")
	if err := checkStoreDirectory(v2); err != nil {
		return result, err
	}
	v2dir := filepath.Join(v2, id)
	if err := checkStoreDirectory(v2dir); err != nil {
		return result, err
	}
	if _, err := os.Lstat(v2dir); err == nil {
		detail, err := inspectFXJournal(v2dir, id, tail)
		if errors.Is(err, ErrInvalidSessionFormat) {
			err = &CorruptFXJournal{ID: id}
		}
		return detail, err
	} else if !errors.Is(err, os.ErrNotExist) {
		return result, err
	}
	dir := filepath.Join(base, id)
	if err := checkLegacyAccess(dir, false); err != nil {
		return result, err
	}
	meta, err := readLegacyHeader(dir, id)
	if err != nil {
		return result, legacyReadError(id, err)
	}
	if meta.Child {
		return result, os.ErrNotExist
	}
	result = Detail{ID: id, Kind: "session_detail", Created: meta.Created, Updated: meta.Updated, Language: meta.Language, History: []InspectTurn{}}
	if meta.Version < 4 {
		apply := fxDetailEvents(&result, "session.json")
		seq := 0
		err := meta.readInlineTurns(false, func(_ int64, kind string, payload json.RawMessage) error { seq++; return apply(seq, kind, payload) })
		result.trimHistory(tail)
		return result, err
	}
	if _, err := readLegacyPermissionFile(filepath.Join(dir, "permissions.json"), false); err != nil && !errors.Is(err, os.ErrNotExist) {
		return Detail{}, legacyReadError(id, err)
	}
	f, err := openSnapshotFile(filepath.Join(dir, "events.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return result, fmt.Errorf("session %s is corrupt; run `gx session recover %s`", id, id)
	}
	if err != nil {
		return result, err
	}
	defer f.Close()
	lines := bufio.NewReader(f)
	apply := fxDetailEvents(&result, "events.jsonl")
	for seq := 1; ; seq++ {
		line, err := lines.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return Detail{}, err
		}
		frame, err := decodeLegacyFrame(line, seq, true)
		if err != nil {
			return Detail{}, fmt.Errorf("session %s can't be read: %v; run `gx doctor`", id, err)
		}
		if err := apply(seq, frame.kind, frame.data); err != nil {
			return Detail{}, err
		}
	}
	result.trimHistory(tail)
	return result, nil
}

// The v1 event file and v2 journal use the same turn payloads.
func fxDetailEvents(result *Detail, file string) func(int, string, json.RawMessage) error {
	var turn *InspectTurn
	var step InspectStep
	compactions := 0
	checkpoint := 0
	return func(seq int, name string, data json.RawMessage) error {
		badFrame := func() error {
			return fmt.Errorf("session %s can't be read: %s line %d does not fit its turn (InvalidConversationFrame); run `gx doctor`", result.ID, file, seq)
		}
		if name == "legacy_inline_compaction" {
			var summary CompactedSummary
			if turn != nil || json.Unmarshal(data, &summary) != nil {
				return badFrame()
			}
			result.History = append(result.History, InspectTurn{Kind: "compacted_summary", CompactedSummary: &summary})
			return nil
		}
		if name == "context_checkpoint" {
			var saved struct {
				Covers  *int `json:"covers_through_seq"`
				Summary string
			}
			if json.Unmarshal(data, &saved) != nil || saved.Covers == nil || saved.Summary == "" || *saved.Covers < checkpoint || *saved.Covers >= seq {
				return badFrame()
			}
			checkpoint = *saved.Covers
			if len(step.Calls) != 0 {
				return badFrame()
			}
			removed := len(result.History) - compactions
			compactions++
			result.History = append(result.History, InspectTurn{Kind: "compacted_summary", CompactedSummary: &CompactedSummary{Summary: saved.Summary, Removed: removed, Compactions: compactions}})
			return nil
		}
		if name == "file_review" {
			if review := readFXFileReview(data); review != nil && turn != nil {
				attach := func(results []InspectResult) bool {
					for i := range results {
						if results[i].ID == review.CallID {
							review.attach(&results[i])
							return true
						}
					}
					return false
				}
				if !attach(step.Results) {
					for i := len(turn.Execution.Steps) - 1; i >= 0; i-- {
						if attach(turn.Execution.Steps[i].Results) {
							break
						}
					}
				}
			}
			return nil
		}
		if name != "user" && turn == nil {
			return badFrame()
		}
		switch name {
		case "user":
			var user TurnUser
			if turn != nil || json.Unmarshal(data, &user) != nil || user.Images == nil {
				return ErrInvalidSessionFormat
			}
			turn = &InspectTurn{Kind: "assistant", User: user, Execution: &TurnExecution{SchemaVersion: 3, Steps: []InspectStep{}, Files: []FileEvidence{}, Steering: []InspectSteering{}}}
		case "assistant":
			var reply struct {
				Text       *string
				Standalone bool `json:"standalone_response"`
			}
			if len(step.Calls) != 0 || json.Unmarshal(data, &reply) != nil || reply.Text == nil {
				return ErrInvalidSessionFormat
			}
			if turn.Assistant != nil && *turn.Assistant != "" {
				turn.finishLegacyStep(&step)
			}
			turn.Assistant = reply.Text
			if reply.Standalone {
				turn.finishLegacyStep(&step)
			}
		case "tool_call":
			if !step.addLegacyCall(data) {
				return badFrame()
			}
		case "context_note":
			turn.Execution.hasContextNotes = true
		case "runtime_context", "turn_effort", "toolbox_menu", "toolbox_noted":
			return nil
		case "tool_result", "legacy_recovery_result", "legacy_archived_result":
			if !step.addLegacyResult(data) {
				return badFrame()
			}
			if name == "legacy_archived_result" {
				var src struct {
					Body    *string
					Preview json.RawMessage `json:"original_preview"`
					Output  string          `json:"original_output"`
				}
				if json.Unmarshal(data, &src) != nil {
					return badFrame()
				}
				r := &step.Results[len(step.Results)-1]
				r.Output = src.Output
				if src.Body != nil {
					r.Handle = ""
				}
				r.Preview = nil
				if src.Preview != nil && string(src.Preview) != "null" {
					p, err := recoveryText(src.Preview)
					if err != nil {
						return err
					}
					r.Preview = &p
				}
			}
			if len(step.Results) == len(step.Calls) {
				turn.finishLegacyStep(&step)
			}
		case "steering":
			var steer struct{ Text *string }
			if len(step.Calls) != 0 || json.Unmarshal(data, &steer) != nil || steer.Text == nil {
				return badFrame()
			}
			turn.Execution.Steering = append(turn.Execution.Steering, InspectSteering{Text: *steer.Text, Prefix: turn.Assistant, After: len(turn.Execution.Steps)})
			turn.Assistant = nil
		case "turn_completed":
			done := struct{ Files []FileEvidence }{Files: []FileEvidence{}}
			if len(step.Calls) != 0 || json.Unmarshal(data, &done) != nil || done.Files == nil {
				return ErrInvalidSessionFormat
			}
			turn.Execution.Files = done.Files
			if turn.Assistant == nil {
				turn.Assistant = new(string)
			}
			result.History = append(result.History, *turn)
			turn = nil
		case "interrupted":
			var interrupted struct {
				Partial     *string  `json:"partial_text"`
				Completed   []string `json:"completed_tool_names"`
				Reason      string   `json:"terminal_reason"`
				EventReason string   `json:"reason"`
				Origin      string   `json:"cancellation_origin"`
				Files       []FileEvidence
			}
			if len(step.Calls) > 1 || len(step.Results) != 0 {
				return badFrame()
			}
			if json.Unmarshal(data, &interrupted) != nil {
				return ErrInvalidSessionFormat
			}
			if len(step.Calls) == 0 && turn.Assistant != nil && *turn.Assistant != "" {
				turn.finishLegacyStep(&step)
			}
			turn.Kind, turn.Assistant = "interrupted", interrupted.Partial
			turn.TerminalReason, turn.CancellationOrigin = interrupted.Reason, interrupted.Origin
			if turn.TerminalReason == "" {
				turn.TerminalReason = interrupted.EventReason
			}
			turn.InterruptedTools = &InterruptedTools{Completed: append([]string{}, interrupted.Completed...)}
			if len(step.Calls) == 1 {
				turn.Call = &step.Calls[0]
				if string(turn.Call.ProviderResult) == "null" {
					turn.Call.ProviderResult = nil
				}
			}
			step = InspectStep{}
			if interrupted.Files != nil {
				turn.Execution.Files = interrupted.Files
			}
			if turn.Execution.IsEmpty() {
				turn.Execution = nil
			}
			result.History = append(result.History, *turn)
			turn = nil
		default:
			return ErrUnsupportedVersion
		}
		return nil
	}
}

// An interrupted migration can still have a stable inline snapshot. Use
// it for discovery only. Opening and converting must respect the marker.
func pendingCatalogHeader(dir, id string) (legacyHeader, error) {
	var empty legacyHeader
	if _, err := os.Lstat(filepath.Join(dir, "authority.json")); !errors.Is(err, os.ErrNotExist) {
		return empty, ErrSessionUpdating
	}
	path := filepath.Join(dir, "session.legacy.json")
	if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
		path = filepath.Join(dir, "session.json")
	} else if err != nil {
		return empty, err
	}
	raw, err := readPendingSnapshot(path)
	if err != nil {
		return empty, err
	}
	header, err := decodeLegacyHeader(raw, id, true)
	if err != nil || header.Version > 2 {
		return empty, ErrSessionUpdating
	}
	return header, nil
}

func readPendingSnapshot(path string) ([]byte, error) {
	f, err := safepath.OpenSessionFile(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	const limit = 256 << 20
	info, err := f.Stat()
	if err != nil || info.Size() > limit {
		return nil, ErrSessionUpdating
	}
	raw, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil || len(raw) > limit {
		return nil, ErrSessionUpdating
	}
	return raw, nil
}

// Catalog discovery counts committed turns without reconstructing their content.
func legacyCatalogSummary(dir, id string) (Summary, error) {
	var s Summary
	m, err := readLegacyHeader(dir, id)
	if errors.Is(err, ErrSessionUpdating) {
		m, err = pendingCatalogHeader(dir, id)
	}
	if err != nil || m.Child {
		return s, err
	}
	if m.Workspace == "" || m.Origin == "" || m.Language == "" {
		return s, ErrInvalidSessionFormat
	}
	s = Summary{ID: id, Workspace: m.Workspace, Origin: m.Origin, Language: m.Language, Updated: m.Updated, displaySummary: displaySummary{Created: m.Created, Title: m.Title}}
	if s.Title == "" {
		s.Title = "Untitled session"
	}
	if m.Version == 3 {
		var display struct {
			Version int `json:"schema_version"`
			Title   string
			Preview *string
			Origin  *string `json:"origin_workspace_root"`
		}
		err := v3Metadata(dir, "display.json", &display)
		if err == nil && display.Version == 1 && display.Title != "" {
			s.Title, s.Preview = display.Title, display.Preview
		} else if err != nil && !errors.Is(err, os.ErrNotExist) && !errors.Is(err, ErrInvalidSessionFormat) {
			return s, err
		}
	}
	if m.Version < 3 {
		s.Origin = ""
	}
	if m.Version < 4 {
		s.Turns = len(m.History)
		if m.archivedRecovery != nil {
			s.Turns++
		}
		s.omitFromPicker = s.Turns == 0
		return s, nil
	}
	f, err := openSnapshotFile(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		return s, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return s, err
	}
	s.omitFromPicker = true
	lines := bufio.NewReader(io.LimitReader(f, info.Size()))
	for seq := 1; ; seq++ {
		line, err := lines.ReadBytes('\n')
		if err == io.EOF {
			return s, nil
		}
		if err != nil {
			return s, err
		}
		frame, err := decodeLegacyFrame(line, seq, false)
		if err != nil {
			return s, err
		}
		switch frame.kind {
		case "turn_completed", "interrupted":
			s.Turns++
			fallthrough
		case "context_checkpoint":
			s.omitFromPicker = false
			s.Updated = max(s.Updated, info.ModTime().UnixMilli())
		}
	}
}
