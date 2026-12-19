package session

import (
	"bufio"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"unicode/utf8"

	"gx/internal/filelock"
	"gx/internal/model"
)

// The preview and result order belong to the transcript. The authenticated
// sidecar body in Operation.Result is available through the original handle.
type legacyToolResult struct {
	ShowPreviewHandle     bool                        `json:",omitempty"`
	RunningAtInterruption bool                        `json:",omitempty"`
	CheckpointCommand     *checkpointCancelledCommand `json:",omitempty"`
	CancelledCommand      bool                        `json:",omitempty"`
	CancelledWait         bool                        `json:",omitempty"`
	WaitedFor             string                      `json:",omitempty"`
	Files                 []FileEvidence              `json:",omitempty"`
	InspectResult
	ProviderResult json.RawMessage
	Order          int
	HasBody        bool
	Replay         string         `json:",omitempty"`
	ReplayFile     string         `json:",omitempty"`
	DiffContent    *fxDiffContent `json:",omitempty"`
}

var legacyReplayName = regexp.MustCompile(`^fx-command-replay-[0-9a-f]{32}-([0-9a-f]{16})\.bin$`)
var legacyResultName = regexp.MustCompile(`^result-[a-zA-Z0-9_-]{1,48}-[0-9a-f]{16}-([0-9a-f]{16})\.txt$`)

var fxBlobResult = regexp.MustCompile(`^result-([0-9a-f]{64})\.txt$`)
var fxBlobReplay = regexp.MustCompile(`^fx-command-replay-([0-9a-f]{64})\.bin$`)

// fx's older result handles identify both the original call and its content.
func legacyInlineHandle(id, name, body string) string {
	part := []byte(name[:min(len(name), 48)])
	for i, c := range part {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-') {
			part[i] = '-'
		}
	}
	if len(part) == 0 {
		part = []byte("call")
	}
	call, digest := sha256.Sum256([]byte(id)), sha256.Sum256([]byte(body))
	return fmt.Sprintf("result-%s-%x-%x.txt", part, call[:8], digest[:8])
}

// RecordedStoppedQuestion recognizes a failure already committed by fx.
// Unlike a pending operation it needs no new recovery decision on reopen.
func (op Operation) RecordedStoppedQuestion() bool {
	return op.Legacy != nil && op.Status == "error" && op.Call.Name == "ask_user_question" &&
		op.DisplayError == "" && (op.Result == fxUnfinishedToolResult ||
		!op.Legacy.HasBody && !op.Legacy.Truncated && op.Legacy.Output == fxUnfinishedToolResult)
}

func importLegacyResult(artifacts fxArtifacts, c InspectCall, r InspectResult, order int, replay string, body *string) (Operation, model.Message, error) {
	op := Operation{Call: c.modelCall(), Status: "completed", Legacy: &legacyToolResult{InspectResult: r, Order: order, Replay: replay, ProviderResult: c.ProviderResult}}
	msg := model.Message{Role: "tool", ToolCallID: c.ID, ToolFailed: r.Status == "failure", Content: r.Output}
	if msg.ToolFailed {
		op.Status = "error"
		if r.Output == DeferredForInstructions {
			op.Status = "deferred"
		}
	}
	// The edit snapshots and the tool's text output have independent handles.
	if artifacts.dir != "" && r.ResultMetadata != nil {
		op.Legacy.DiffContent = loadFXDiffContent(artifacts, c.ID, r.Presentation)
	}
	if body != nil {
		if len(*body) != r.StoredBytes || ResultHandle(*body) != r.Handle {
			return op, msg, ErrInvalidSessionFormat
		}
		op.Result, op.Legacy.HasBody = *body, true
		op.Legacy.Output = *body
		msg.Content = op.modelOutput()
		return op, msg, nil
	}
	match := legacyResultName.FindStringSubmatch(r.Handle)
	folder, name := "tool-results", r.Handle
	if blob := fxBlobResult.FindStringSubmatch(r.Handle); blob != nil {
		match, folder, name = blob, "blobs", blob[1]
	}
	if match == nil || r.StoredBytes > 8<<20 {
		return op, msg, ErrInvalidSessionFormat
	}
	path, digest, err := artifacts.locate(folder, name, match[1])
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return op, msg, err
	}
	var f *os.File
	if err == nil {
		f, err = openSnapshotFile(path)
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return op, msg, err
	}
	if f != nil {
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, int64(r.StoredBytes)+1))
		if err != nil {
			return op, msg, err
		}
		sum := sha256.Sum256(data)
		if len(data) == r.StoredBytes && strings.HasPrefix(hex.EncodeToString(sum[:]), digest) && utf8.Valid(data) {
			op.Result = string(data)
			op.Legacy.HasBody = true
		}
	}
	if folder == "blobs" && !op.Legacy.HasBody {
		return op, msg, fmt.Errorf("cannot restore fx tool result %s: %w", r.Handle, ErrInvalidSessionFormat)
	}
	msg.Content = op.modelOutput()
	return op, msg, nil
}

// A cancelled fx call ends the turn without a tool_result event. Both provider
// protocols and ledger recovery need the same failure text on later requests.
func (s *Session) importInterruptedTool(artifacts fxArtifacts, call model.Call, replay *string) (Operation, model.Message, error) {
	r := &legacyToolResult{}
	if replay != nil {
		r.Replay = *replay
		if err := s.importLegacyReplay(artifacts, r); err != nil {
			return Operation{}, model.Message{}, err
		}
	}
	op, result := interruptedToolResult(call, r)
	return op, result, nil
}

func interruptedToolResult(call model.Call, r *legacyToolResult) (Operation, model.Message) {
	output := "aborted by user"
	if r.ReplayFile != "" || r.CheckpointCommand != nil && (legacyReplayName.MatchString(r.Replay) || fxBlobReplay.MatchString(r.Replay)) {
		output = cancelledCommandReceipt(r.Replay)
	}
	r.InspectResult = InspectResult{ResultMetadata: &ResultMetadata{}, ID: call.ID, Name: call.Name, Status: "failure", Output: output, StoredBytes: len(output), OutputBytes: len(output)}
	op := Operation{Call: call, Status: "cancelled", Result: output, Legacy: r}
	return op, model.Message{Role: "tool", ToolCallID: call.ID, Content: output, ToolFailed: true, InterruptedTool: true}
}

func (op Operation) modelOutput() string {
	r := op.Legacy
	if r == nil {
		return ToolResultRecord{Text: op.Result, CommandResult: op.CommandResult}.ModelOutput(op.Status)
	}
	if r.Truncated {
		preview := r.Output
		if r.Preview != nil {
			preview = *r.Preview
		}
		return fmt.Sprintf("<tool_result_preview handle=\"%s\" stored_bytes=\"%d\">\n%s\n</tool_result_preview>\n<tool_result_handle>%s</tool_result_handle>\nFull result is stored outside session JSON. Use read_tool_result with this handle to inspect a byte range or literal query.", r.Handle, r.StoredBytes, preview, r.Handle)
	}
	if len(r.Output) == r.StoredBytes {
		return r.Output
	}
	if r.HasBody {
		return op.Result
	}
	return "Saved tool-result content is unavailable. The complete output could not be restored."
}

// Decode a replay once so existing byte-offset and search readers work on the
// original output stream. The destination is shared by forks and retries.
func (s *Session) importLegacyReplay(artifacts fxArtifacts, r *legacyToolResult) error {
	match := legacyReplayName.FindStringSubmatch(r.Replay)
	folder, name := "logs/commands", r.Replay
	if blob := fxBlobReplay.FindStringSubmatch(r.Replay); blob != nil {
		match, folder, name = blob, "blobs", blob[1]
	}
	if match == nil {
		return nil
	}
	src, expected, err := artifacts.locate(folder, name, match[1])
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	f, err := openSnapshotFile(src)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	tmp, err := s.NewShellReplay()
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()
	hash := sha256.New()
	reader := bufio.NewReader(io.TeeReader(f, hash))
	var magic [8]byte
	if _, err = io.ReadFull(reader, magic[:]); err != nil || string(magic[:]) != "FXRPLY01" {
		return nil
	}
	// Keep the channel and length of each original frame alongside the
	// decoded stream. These bytes reconstruct the original without storing
	// a second copy of the command output.
	index, err := os.CreateTemp(filepath.Dir(tmp.Name()), ".frames-*")
	if err != nil {
		return err
	}
	defer os.Remove(index.Name())
	defer index.Close()
	frames := bufio.NewWriter(index)
	for {
		var frame [9]byte
		_, err = io.ReadFull(reader, frame[:])
		if err == io.EOF {
			break
		}
		n := binary.LittleEndian.Uint64(frame[1:])
		if err != nil || frame[0] > 1 || n == 0 || n > 1<<20 {
			return nil
		}
		if _, err := frames.Write(frame[:]); err != nil {
			return err
		}
		if _, err = io.CopyN(tmp, reader, int64(n)); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
	}
	digest := hex.EncodeToString(hash.Sum(nil))
	if !strings.HasPrefix(digest, expected) {
		return nil
	}
	if err = tmp.Sync(); err != nil {
		return err
	}
	if err = tmp.Close(); err != nil {
		return err
	}
	r.ReplayFile = replayPrefix + digest[:32] + ".bin"
	path := filepath.Join(filepath.Dir(tmp.Name()), r.ReplayFile)
	if err := frames.Flush(); err != nil {
		return err
	}
	if err := index.Sync(); err != nil {
		return err
	}
	if err := index.Close(); err != nil {
		return err
	}
	if err := os.Rename(index.Name(), path+".frames"); err != nil {
		return err
	}
	if err = os.Rename(tmp.Name(), path); err != nil {
		return err
	}
	return filelock.SyncDir(filepath.Dir(path))
}

// Verify both saved files against the digest of the original framed replay.
// An older import may have only the decoded output, in which case v1 stays.
func savedLegacyReplay(profile string, filename string, original [sha256.Size]byte) bool {
	return verifyFramedReplay(profile, filename, hex.EncodeToString(original[:]))
}

// A moved handle carries a digest prefix. Check both that prefix and the
// longer digest in the local filename against the reconstructed fx stream.
func verifyFramedReplay(profile, filename, expected string) bool {
	id, ok := strings.CutPrefix(filename, replayPrefix)
	if !ok || len(id) != 32+len(".bin") || !strings.HasSuffix(id, ".bin") || len(expected) < 16 {
		return false
	}
	id = strings.TrimSuffix(id, ".bin")
	if _, err := hex.DecodeString(id); err != nil || !strings.HasPrefix(id, expected[:16]) {
		return false
	}
	dir := filepath.Join(profile, "shell-replays")
	if err := checkStoreDirectory(dir); err != nil {
		return false
	}
	path := filepath.Join(dir, filename)
	payload, err := openSnapshotFile(path)
	if err != nil {
		return false
	}
	defer payload.Close()
	index, err := openSnapshotFile(path + ".frames")
	if err != nil {
		return false
	}
	defer index.Close()
	frames := bufio.NewReader(index)
	h := sha256.New()
	io.WriteString(h, "FXRPLY01")
	var frame [9]byte
	for {
		_, err := io.ReadFull(frames, frame[:])
		if err == io.EOF {
			break
		}
		n := binary.LittleEndian.Uint64(frame[1:])
		if err != nil || frame[0] > 1 || n == 0 || n > 1<<20 {
			return false
		}
		h.Write(frame[:])
		if _, err := io.CopyN(h, payload, int64(n)); err != nil {
			return false
		}
	}
	if n, err := payload.Read(frame[:1]); n != 0 || err != io.EOF {
		return false
	}
	digest := hex.EncodeToString(h.Sum(nil))
	return strings.HasPrefix(digest, expected) && strings.HasPrefix(digest, id)
}

// Recovery can replace an open turn while fx keeps its result files available
// by handle. Keep only those files' lookup information outside the turn ledger.
type legacyRecoveredOutputs struct {
	PromptIndex int
	Results     map[string]string `json:",omitempty"`
	Replays     map[string]string `json:",omitempty"`
}

func (state *snapshot) keepRecoveredOutputs(ops []Operation) {
	out := legacyRecoveredOutputs{PromptIndex: len(state.Messages)}
	for _, op := range ops {
		r := op.Legacy
		if r == nil {
			continue
		}
		if r.HasBody && r.ResultMetadata != nil && r.Handle != "" {
			if out.Results == nil {
				out.Results = make(map[string]string)
			}
			out.Results[r.Handle] = op.Result
		}
		if r.Replay != "" && r.ReplayFile != "" {
			if out.Replays == nil {
				out.Replays = make(map[string]string)
			}
			out.Replays[r.Replay] = r.ReplayFile
		}
	}
	if len(out.Results)+len(out.Replays) > 0 {
		state.RecoveredOutputs = &out
	}
}

// Detached outputs are outside the sealed turn ledger. Only reattach them
// when the replacement prompt survived and the saved data verifies.
func (state *snapshot) restoreDetachedOutputs(profile string, raw json.RawMessage) bool {
	if len(raw) == 0 {
		return true
	}
	out := legacyRecoveredOutputs{PromptIndex: -1}
	if json.Unmarshal(raw, &out) != nil || out.PromptIndex < 0 {
		return false
	}
	if out.PromptIndex >= len(state.Messages) {
		return true
	}
	if state.Messages[out.PromptIndex].Role != "user" {
		return false
	}
	complete := true
	for name, body := range out.Results {
		m := legacyResultName.FindStringSubmatch(name)
		if m == nil {
			m = fxBlobResult.FindStringSubmatch(name)
		}
		if m == nil || len(body) > 8<<20 || !strings.HasPrefix(fmt.Sprintf("%x", sha256.Sum256([]byte(body))), m[1]) {
			delete(out.Results, name)
			complete = false
		}
	}
	for name, file := range out.Replays {
		m := legacyReplayName.FindStringSubmatch(name)
		if m == nil {
			m = fxBlobReplay.FindStringSubmatch(name)
		}
		if m == nil || !verifyFramedReplay(profile, file, m[1]) {
			delete(out.Replays, name)
			complete = false
		}
	}
	if len(out.Results)+len(out.Replays) > 0 {
		state.RecoveredOutputs = &out
	}
	return complete
}
