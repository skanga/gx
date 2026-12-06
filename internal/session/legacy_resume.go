package session

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"time"

	"gx/internal/filelock"
	"gx/internal/model"
)

var legacyGeneratedID = regexp.MustCompile(`^[A-Za-z0-9_-]{12}$`)

func openLegacyConversation(root, repo, id string, rebind bool) (*Session, error) {
	base, err := sessionCatalogDir(root)
	if err != nil {
		return nil, err
	}
	source := filepath.Join(base, id)
	if err := checkStoreDirectory(source); err != nil {
		return nil, err
	}
	info, err := os.Lstat(source)
	if err != nil {
		return nil, err
	}
	if runtime.GOOS != "windows" && info.Mode().Perm()&0022 != 0 {
		return nil, ErrUnsafeRecoveryPath
	}
	meta, err := readLegacyHeader(source, id)
	if err != nil {
		return nil, err
	}
	if meta.Child || (!rebind && repo != meta.Workspace) {
		return nil, os.ErrNotExist
	}
	if !filepath.IsAbs(meta.Origin) || !filepath.IsAbs(meta.Workspace) {
		return nil, ErrInvalidSessionFormat
	}
	dir, err := sessionDir(root, meta.Origin)
	if err != nil {
		return nil, err
	}
	if err = ensureDir(dir); err != nil {
		return nil, err
	}
	s, err := lockSession(dir, repo, id)
	if err != nil {
		return nil, err
	}
	if err = s.load(repo, rebind); errors.Is(err, os.ErrNotExist) {
		// A racing conversion can publish the snapshot before we take its lock.
		if _, e := os.Lstat(s.path); errors.Is(e, os.ErrNotExist) {
			err = s.importLegacy(source, repo, id, rebind)
		}
	}
	if err != nil {
		s.Close()
		return nil, err
	}
	return s, nil
}

func (s *Session) importLegacy(dir, repo, id string, rebind bool) error {
	lockPath := filepath.Join(dir, "session.lock")
	info, err := os.Lstat(lockPath)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if info != nil && !info.Mode().IsRegular() {
		return ErrUnsafeRecoveryPath
	}
	lock, err := filelock.Try(lockPath)
	if err != nil {
		return err
	}
	defer lock.Close()
	m, err := readLegacyHeader(dir, id)
	if err != nil {
		return err
	}
	if m.Child || (!rebind && repo != m.Workspace) {
		return os.ErrNotExist
	}
	if filepath.Base(filepath.Dir(s.path)) != repositoryKey(m.Origin) {
		return ErrInvalidSessionFormat
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			return err
		}
		if info.Mode()&os.ModeSymlink != 0 || (runtime.GOOS != "windows" && info.Mode().Perm()&0022 != 0) {
			return ErrUnsafeRecoveryPath
		}
		switch e.Name() {
		case "history-cache.bin", "session.json", "session.lock", "events.jsonl", "owner.live", "tool-results", "logs", "images":
		case "permissions.json":
			if err := checkLegacyRules(filepath.Join(dir, e.Name())); err != nil {
				return err
			}
		default:
			return fmt.Errorf("legacy session contains %s, which gx cannot import yet", e.Name())
		}
	}
	f, err := openSnapshotFile(filepath.Join(dir, "events.jsonl"))
	if err != nil {
		return err
	}
	defer f.Close()
	state := snapshot{Version: 1, Repository: m.Origin, Workspace: repo, Title: m.Title, Language: m.Language, Effort: m.Effort, Fast: m.Fast, Ultrafast: m.Ultrafast}
	if m.Model != "" {
		state.Model = &modelPreference{Connection: m.Provider, ID: m.Model}
	}
	if err = s.readLegacyTurns(&state, dir, f); err != nil {
		return err
	}
	activity := max(time.UnixMilli(m.Updated).UnixNano(), state.ActiveAt)
	title := m.Title
	if title == "" {
		title = "Untitled session"
	}
	return s.saveWithSummary(state, activity, &displaySummary{Created: m.Created, Title: title, Turns: len(state.TurnSeals)})
}

func checkLegacyRules(path string) error {
	f, err := openSnapshotFile(path)
	if err != nil {
		return err
	}
	defer f.Close()
	var rules struct {
		Version int `json:"schema_version"`
		Rules   []json.RawMessage
	}
	d := json.NewDecoder(f)
	if d.Decode(&rules) != nil || d.Decode(new(json.RawMessage)) != io.EOF || rules.Version != 2 || rules.Rules == nil {
		return ErrInvalidSessionFormat
	}
	if len(rules.Rules) > 0 {
		return errors.New("gx cannot import these saved permission rules yet")
	}
	return nil
}

func (s *Session) readLegacyTurns(state *snapshot, dir string, f io.Reader) error {
	reader := bufio.NewReader(f)
	var prompt, reply *model.Message
	var step InspectStep
	var messages []model.Message
	seenCalls := make(map[string]bool)
	for seq := 1; ; seq++ {
		line, err := reader.ReadBytes('\n')
		if err == io.EOF {
			if len(line) != 0 || reply != nil || len(step.Calls) > 0 {
				return errors.New("gx cannot import an unfinished legacy turn yet")
			}
			if prompt != nil {
				state.Messages = append(state.Messages, *prompt)
				state.Messages = append(state.Messages, messages...)
				state.Interrupted = true
				state.sealFinishedTurns()
			}
			return nil
		}
		if err != nil {
			return err
		}
		var frame struct {
			Version int `json:"schema_version"`
			Seq     int
			Stamp   int64 `json:"timestamp_ms"`
			Event   map[string]json.RawMessage
		}
		if json.Unmarshal(line, &frame) != nil || frame.Version != 3 || frame.Seq != seq || len(frame.Event) != 1 {
			return ErrInvalidSessionFormat
		}
		state.ActiveAt = time.UnixMilli(frame.Stamp).UnixNano()
		for kind, data := range frame.Event {
			switch kind {
			case "user":
				var user struct {
					Text   *string
					Images []legacyPromptImage
					Work   *string `json:"work_id"`
				}
				if prompt != nil || json.Unmarshal(data, &user) != nil || user.Text == nil {
					return ErrInvalidSessionFormat
				}
				if user.Work != nil {
					return errors.New("gx cannot import this legacy child task yet")
				}
				images, err := restoreLegacyImages(dir, user.Images)
				if err != nil {
					return err
				}
				prompt = &model.Message{Role: "user", Content: *user.Text, SentAtMS: frame.Stamp, Images: images}
			case "assistant":
				var answer struct {
					Text       *string
					Replay     json.RawMessage `json:"provider_replay"`
					Standalone bool            `json:"standalone_response"`
				}
				if prompt == nil || reply != nil || len(step.Calls) > 0 || json.Unmarshal(data, &answer) != nil || answer.Text == nil {
					return ErrInvalidSessionFormat
				}
				if answer.Standalone || len(answer.Replay) > 0 && string(answer.Replay) != "null" {
					return errors.New("gx cannot import this legacy assistant step yet")
				}
				reply = &model.Message{Role: "assistant", Content: *answer.Text}
			case "tool_call":
				if prompt == nil || !step.addLegacyCall(data) {
					return ErrInvalidSessionFormat
				}
				id := step.Calls[len(step.Calls)-1].ID
				if seenCalls[id] {
					return ErrInvalidSessionFormat
				}
				seenCalls[id] = true
			case "tool_result":
				if !step.addLegacyResult(data) {
					return ErrInvalidSessionFormat
				}
				result := step.Results[len(step.Results)-1]
				var extra struct {
					Image  *string `json:"tool_image_handle"`
					Replay string  `json:"command_replay_ref"`
				}
				if err := json.Unmarshal(data, &extra); err != nil {
					return err
				}
				call := step.Calls[0]
				for _, c := range step.Calls {
					if c.ID == result.ID {
						call = c
						break
					}
				}
				op, msg, err := importLegacyResult(dir, call, result, len(step.Results)-1, extra.Replay)
				if err != nil {
					return err
				}
				if extra.Image != nil {
					msg.ToolImageHandle = *extra.Image
					if err := s.importLegacyToolImages(dir, *extra.Image); err != nil {
						return err
					}
				}
				if op.Legacy.Replay != "" {
					if err := s.importLegacyReplay(dir, op.Legacy); err != nil {
						return err
					}
				}
				state.Operations = append(state.Operations, op)
				if len(step.Results) == 1 {
					if reply == nil {
						reply = &model.Message{Role: "assistant"}
					}
					for _, c := range step.Calls {
						reply.Calls = append(reply.Calls, model.Call{ID: c.ID, Name: c.Name, Arguments: c.Arguments})
					}
					messages = append(messages, *reply)
					reply = nil
				}
				messages = append(messages, msg)
				if len(step.Calls) == len(step.Results) {
					step = InspectStep{}
				}
			case "turn_completed", "interrupted":
				var end struct {
					Files   []FileEvidence
					Partial string `json:"partial_text"`
					Summary *struct {
						Completed int64 `json:"completed_at_ms"`
						Duration  int64 `json:"turn_duration_ms"`
						Tokens    struct {
							Input  uint64 `json:"input_tokens"`
							Output uint64 `json:"output_tokens"`
						} `json:"token_progress"`
					} `json:"turn_summary"`
				}
				if prompt == nil || len(step.Calls) > 0 || json.Unmarshal(data, &end) != nil {
					return ErrInvalidSessionFormat
				}
				if len(end.Files) > 0 {
					return errors.New("gx cannot import this legacy turn's file evidence yet")
				}
				var summary *model.TurnSummary
				if v := end.Summary; v != nil {
					summary = &model.TurnSummary{CompletedMS: v.Completed, DurationMS: v.Duration, Input: v.Tokens.Input, Output: v.Tokens.Output}
				}
				state.Messages = append(state.Messages, *prompt)
				state.Messages = append(state.Messages, messages...)
				messages = nil
				state.Interrupted = kind == "interrupted"
				if state.Interrupted {
					if reply != nil {
						return errors.New("gx cannot import this interrupted assistant step yet")
					}
					last := &state.Messages[len(state.Messages)-1]
					last.InterruptedReply = end.Partial
					last.TurnSummary = summary
				} else {
					if reply == nil {
						reply = &model.Message{Role: "assistant"}
					}
					reply.TurnSummary = summary
					state.Messages = append(state.Messages, *reply)
				}
				state.sealFinishedTurns()
				prompt, reply = nil, nil
			default:
				return fmt.Errorf("gx cannot import legacy %s events yet", kind)
			}
		}
	}
}
