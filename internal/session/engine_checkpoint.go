package session

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strings"

	"gx/internal/attachment"
	"gx/internal/jsonwire"
	"gx/internal/model"
)

const maxEngineCheckpoint = 4 << 20
const checkpointHeader = 44

var invalidCheckpoint = errors.New("invalid engine checkpoint")
var unsupportedHistory = errors.New("unsupported history in engine checkpoint")

type checkpointImage struct {
	ID       int              `json:"id"`
	Path     string           `json:"path"`
	Type     string           `json:"media_type"`
	Digest   *string          `json:"snapshot_sha256"`
	Blob     *int             `json:"inline_blob,omitempty"`
	Source   savedImageRef    `json:"source_ref,omitempty"`
	Ref      string           `json:"inline_ref,omitempty"`
	Size     *int             `json:"inline_size,omitempty"`
	Dropped  bool             `json:"dropped,omitempty"`
	Inline   json.RawMessage  `json:"inline_data,omitempty"`
	Snapshot *json.RawMessage `json:"snapshot_path,omitempty"`
}
type checkpointUser struct {
	Text   *string           `json:"text"`
	Images []checkpointImage `json:"images"`
}
type checkpointTurn struct {
	*CompactedSummary
	*checkpointInterruption
	Kind      string               `json:"kind"`
	User      *checkpointUser      `json:"user,omitempty"`
	Assistant *string              `json:"assistant,omitempty"`
	Execution *checkpointExecution `json:"execution,omitempty"`
	Replay    json.RawMessage      `json:"provider_replay,omitempty"`
}
type engineHistory struct {
	lastClosedID string
	restoredMeta CheckpointMeta
	Meta         json.RawMessage `json:"meta,omitempty"`
	operations   []Operation
	checkpoints  []Checkpoint
	History      []checkpointTurn `json:"history"`
	Usage        *model.Usage     `json:"usage"`
}

func (s *Session) EngineCheckpoint() ([]byte, error) {
	return s.EngineCheckpointWithMeta(CheckpointMeta{})
}
func (s *Session) EngineCheckpointWithMeta(meta CheckpointMeta) ([]byte, error) {
	return s.engineCheckpoint(meta, false)
}

// EngineCheckpointWithImageRefs references verified host-stored prompt images
// by digest and embeds images from earlier turns that have no host copy.
func (s *Session) EngineCheckpointWithImageRefs(meta CheckpointMeta) ([]byte, error) {
	return s.engineCheckpoint(meta, true)
}

func (s *Session) engineCheckpoint(meta CheckpointMeta, namedImages bool) ([]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.state.SuspendedSystem != nil {
		return nil, unsupportedHistory
	}

	return s.encodeEngineTurns(s.state, meta, namedImages, binaryHistory)
}

type historyEncoding int

const (
	binaryHistory historyEncoding = iota
	journalSingleTurn
	journalClosedHistory
)

// encodeEngineTurns is called with the session lock held. A journal record carries its images inline.
func (s *Session) encodeEngineTurns(state snapshot, meta CheckpointMeta, namedImages bool, encoding historyEncoding) ([]byte, error) {
	msgs := state.Messages
	h := engineHistory{History: []checkpointTurn{}, Usage: new(model.Usage)}
	if !meta.valid() {
		return nil, errCheckpointMeta
	}
	if meta != (CheckpointMeta{}) {
		h.Meta, _ = json.Marshal(meta)
	}
	h.Usage.Add(state.ImportedUsage)
	usageMessages := msgs
	if state.SuspendedSystem != nil && encoding != journalSingleTurn {
		start := lastUserIndex(msgs)
		if start < 0 {
			return nil, unsupportedHistory
		}
		usageMessages = msgs[:start]
	}
	for _, m := range usageMessages {
		h.Usage.Add(m.Usage)
	}
	if encoding != journalSingleTurn && len(state.Checkpoints) > 0 {
		summary, retained, err := portableCompaction(state)
		if err != nil {
			return nil, err
		}
		h.History = append(h.History, checkpointTurn{Kind: "compacted_summary", CompactedSummary: summary})
		msgs = retained
	}
	if encoding != journalSingleTurn && state.SuspendedSystem != nil {
		start := lastUserIndex(msgs)
		if start < 0 {
			return nil, unsupportedHistory
		}
		msgs = msgs[:start]
		end := len(usageMessages)
		n := len(state.TurnSeals)
		state.Interrupted = n > 0 && state.TurnSeals[n-1].End == end && state.TurnSeals[n-1].Interrupted
	}
	if namedImages && encoding == binaryHistory {
		window := s.imageWindow
		if window.Images == 0 {
			window = DefaultImageWindow()
		}
		var err error
		msgs, _, err = s.windowHistory(msgs, window)
		if err != nil {
			return nil, err
		}
		for i, m := range msgs {
			if m.ToolImageHandle != "" {
				msgs[i].Content = strings.TrimPrefix(m.Content, imageResultNotice(m.ToolImageHandle))
				msgs[i].ToolImageHandle = ""
			}
		}
	}
	version := uint16(2)
	var blobs [][]byte
	size := checkpointHeader + 8
	ops := state.operationIndex()
	msgs, err := splitStoppedBatches(msgs, ops, state.Interrupted)
	if err != nil {
		return nil, err
	}
	for i := 0; i < len(msgs); {
		if len(h.History) >= 1024 {
			return nil, errors.New("engine checkpoint is too large")
		}
		u := &msgs[i]
		i++
		if u.Role != "user" {
			return nil, unsupportedHistory
		}
		execution := checkpointExecution{Version: 10, Steering: []json.RawMessage{}, Steps: []checkpointStep{}, Files: []json.RawMessage{}}
		var evidence TurnExecution
		if u.FileEvidence != nil {
			evidence.Files = *u.FileEvidence
		}
		if u.RuntimeBase != "" {
			execution.Version = 12
			execution.Notes = &[]checkpointNote{}
			blocks := u.RuntimeBlocks
			if len(blocks) == 0 {
				blocks = []string{u.RuntimeBase}
			}
			execution.Runtime, _ = json.Marshal(blocks)
		}
		if err := execution.saveTurnSettings(u); err != nil {
			return nil, err
		}
		execution.addBoundaryNotes(*u)
		var pending *checkpointCall
		var command *checkpointCancelledCommand
		var partial string
		for i < len(msgs) && (msgs[i].Role == "steering" || len(msgs[i].Calls) > 0 || msgs[i].StandaloneResponse) {
			if msgs[i].Role == "steering" {
				if err := execution.addSteering(msgs[i], msgs[i-1].InterruptedReply); err != nil {
					return nil, err
				}
				i++
				continue
			}
			if msgs[i].StandaloneResponse && len(msgs[i].Calls) == 0 {
				final, step, err := splitHostedCheckpoint(msgs[i])
				if err != nil {
					return nil, err
				}
				if step == nil || final.Content != "" || len(final.Gateway.Parts) > 0 {
					return nil, unsupportedHistory
				}
				execution.Steps = append(execution.Steps, *step)
				execution.addBoundaryNotes(msgs[i])
				i++
				continue
			}
			req := &msgs[i]
			if u.FileEvidence == nil {
				for _, call := range req.Calls {
					op, ok := ops[call.ID]
					if op.Legacy != nil {
						// Older snapshots attached imported file records to the operation.
						evidence.Files = append(evidence.Files, op.Legacy.Files...)
					} else if ok {
						evidence.recordFile(op)
					}
				}
			}
			if len(req.Calls) == 1 && interruptedCheckpointCall(msgs, i, ops[req.Calls[0].ID]) {
				c := req.Calls[0]
				pending = &checkpointCall{ID: c.ID, Name: c.Name, Arguments: c.Arguments}
				op := ops[c.ID]
				if saved := op.Legacy; saved != nil {
					command = saved.CheckpointCommand
					if saved.CancelledCommand && command == nil && pending.isCapturedCommand() {
						command = &checkpointCancelledCommand{Replay: &checkpointOutputReplay{Kind: "unavailable"}}
					}
					if saved.ProviderResult != nil && json.Unmarshal(saved.ProviderResult, &pending.ProviderResult) != nil {
						return nil, invalidCheckpoint
					}
				} else if op.CommandResult != nil && op.CommandResult.OutputFile != nil && pending.isCapturedCommand() {
					command = &checkpointCancelledCommand{Replay: &checkpointOutputReplay{Kind: "unavailable"}}
				}

				partial = req.Content
				i++
				if i < len(msgs) && msgs[i].Role == "tool" && msgs[i].ToolCallID == c.ID {
					i++
				}
				break
			}
			end := i + 1 + len(req.Calls)
			if end > len(msgs) {
				return nil, unsupportedHistory
			}
			step, err := s.checkpointBatch(req, msgs[i+1:end], ops, namedImages)
			if err != nil {
				return nil, err
			}
			execution.Steps = append(execution.Steps, step)
			for _, r := range step.Results {
				for _, img := range r.Images {
					if img.Data != nil {
						size += len(*img.Data)
					}
					size += len(img.SourceRef)
					if img.Ref != "" {
						version = max(version, 3)
					}
				}
			}
			if size > maxEngineCheckpoint {
				return nil, errors.New("engine checkpoint is too large")
			}
			size += len(req.Content)
			for _, call := range req.Calls {
				size += len(call.Arguments) + len(call.Name) + len(call.ID)
			}
			for j, m := range msgs[i+1 : end] {
				size += len(m.Content)
				if m.RuntimeUpdate != "" || len(m.BoundaryNotes) > 0 {
					if i+1+j != end-1 {
						return nil, unsupportedHistory
					}
					execution.addBoundaryNotes(m)
				}
			}
			i = end
		}
		for _, file := range evidence.Files {
			raw, err := json.Marshal(file)
			if err != nil {
				return nil, err
			}
			execution.Files = append(execution.Files, raw)
		}
		turn := checkpointTurn{Kind: "assistant", Execution: &execution}
		if i == len(msgs) || msgs[i].Role == "user" {
			if i == len(msgs) && !state.Interrupted {
				return nil, unsupportedHistory
			}
			last := msgs[i-1]
			if partial == "" {
				partial = last.InterruptedReply
			}
			turn.setInterruption(*u, last, pending, partial)
			turn.Command = command
			if err := turn.validateInterruption(); err != nil {
				return nil, err
			}
		} else {
			a := &msgs[i]
			if pending != nil || !a.EndsTurn() {
				return nil, unsupportedHistory
			}
			i++
			final, hosted, err := splitHostedCheckpoint(*a)
			if err != nil {
				return nil, err
			}
			if hosted != nil {
				execution.Steps = append(execution.Steps, *hosted)
			}
			turn.Replay, err = encodeCheckpointReplay(&final)
			if err != nil {
				return nil, err
			}
			turn.Assistant = &a.Content
		}
		size += len(u.Content)
		if turn.Assistant != nil {
			size += len(*turn.Assistant)
		}
		if size > maxEngineCheckpoint {
			return nil, errors.New("engine checkpoint is too large")
		}
		user := checkpointUser{Text: &u.Content, Images: make([]checkpointImage, 0, len(u.Images))}
		for _, im := range u.Images {
			if im.DroppedDigest != "" {
				if !validArtifactDigest(im.DroppedDigest) || im.Base64 != "" || im.ID <= 0 || !attachment.SupportedImageType(im.MediaType) {
					return nil, invalidCheckpoint
				}
				user.Images = append(user.Images, checkpointImage{ID: im.ID, Path: im.Name, Type: im.MediaType, Digest: &im.DroppedDigest, Source: savedImageRef(im.SourceRef), Dropped: true})
				version = max(version, 3)
				continue
			}
			if im.Base64 == "" && im.SourceRef != "" && im.ID > 0 && attachment.SupportedImageType(im.MediaType) {
				user.Images = append(user.Images, checkpointImage{ID: im.ID, Path: im.Name, Type: im.MediaType, Source: savedImageRef(im.SourceRef)})
				continue
			}
			named := namedImages && im.StoredDigest != ""
			if !named {
				size += 4 + base64.StdEncoding.DecodedLen(len(im.Base64))
				if size > maxEngineCheckpoint+2 {
					return nil, errors.New("engine checkpoint is too large")
				}
			}
			raw, err := base64.StdEncoding.DecodeString(im.Base64)
			if err != nil || len(raw) == 0 {
				return nil, unsupportedHistory
			}
			sum := sha256.Sum256(raw)
			digest := hex.EncodeToString(sum[:])
			entry := checkpointImage{ID: im.ID, Path: im.Name, Type: im.MediaType, Digest: &digest, Source: savedImageRef(im.SourceRef)}
			if named {
				if digest != im.StoredDigest {
					return nil, invalidCheckpoint
				}
				n := len(raw)
				entry.Ref, entry.Size = digest, &n
				version = max(version, 3)
			} else {
				if encoding != binaryHistory {
					entry.Inline, err = json.Marshal(jsonwire.DurableText(raw))
					if err != nil {
						return nil, err
					}
					user.Images = append(user.Images, entry)
					continue
				}
				idx := len(blobs)
				entry.Blob = &idx
				blobs = append(blobs, raw)
			}
			user.Images = append(user.Images, entry)
		}
		if execution.Version >= 11 {
			version = 4
		}
		turn.User = &user
		h.History = append(h.History, turn)
	}
	if encoding == journalClosedHistory {
		return json.Marshal(h.History)
	}
	if encoding == journalSingleTurn {
		if len(h.History) != 1 {
			return nil, unsupportedHistory
		}
		return json.Marshal(h.History[0])
	}
	data, err := json.Marshal(h)
	if err != nil {
		return nil, err
	}
	total := checkpointHeader + 8 + len(data)
	for _, b := range blobs {
		total += 4 + len(b)
	}
	if total > maxEngineCheckpoint {
		return nil, errors.New("engine checkpoint is too large")
	}
	out := make([]byte, checkpointHeader, total)
	copy(out, "FXCP")
	binary.LittleEndian.PutUint16(out[4:], version)
	binary.LittleEndian.PutUint32(out[8:], uint32(total-checkpointHeader))
	out = binary.LittleEndian.AppendUint32(out, uint32(len(data)))
	out = append(out, data...)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(blobs)))
	for _, b := range blobs {
		out = binary.LittleEndian.AppendUint32(out, uint32(len(b)))
		out = append(out, b...)
	}
	sum := sha256.Sum256(out[checkpointHeader:])
	copy(out[12:], sum[:])
	return out, nil
}

func decodeEngineHistory(data []byte) (engineHistory, []model.Message, error) {
	return decodeEngineHistoryWithImages(data, nil, ImageWindow{})
}

// readImage returns the original image bytes for a lowercase SHA-256 digest.
func decodeEngineHistoryWithImages(data []byte, readImage func(string) ([]byte, error), window ImageWindow) (engineHistory, []model.Message, error) {
	images := checkpointImageResolver{readImage: readImage, descriptors: make(map[string]checkpointImageDescriptor)}
	h, msgs, err := parseEngineHistory(data, &images)
	if err != nil {
		return h, nil, err
	}
	window.applyWithDescriptors(msgs, false, images.descriptors)
	if err := images.load(msgs); err != nil {
		return h, nil, err
	}
	return h, msgs, nil
}

func parseEngineHistory(data []byte, images *checkpointImageResolver) (engineHistory, []model.Message, error) {
	var h engineHistory
	if len(data) < checkpointHeader || len(data) > maxEngineCheckpoint || string(data[:4]) != "FXCP" {
		return h, nil, invalidCheckpoint
	}
	version := uint32(binary.LittleEndian.Uint16(data[4:]))
	if version < 1 || version > 4 {
		return h, nil, ErrNewerEngineFormat
	}
	if binary.LittleEndian.Uint16(data[6:]) != 0 || uint64(binary.LittleEndian.Uint32(data[8:])) != uint64(len(data)-checkpointHeader) {
		return h, nil, invalidCheckpoint
	}
	images.named = version >= 3
	p := data[checkpointHeader:]
	sum := sha256.Sum256(p)
	if !bytes.Equal(sum[:], data[12:checkpointHeader]) {
		return h, nil, invalidCheckpoint
	}
	readSection := func() []byte {
		if len(p) < 4 {
			return nil
		}
		n := uint64(binary.LittleEndian.Uint32(p))
		if n > uint64(len(p)-4) {
			return nil
		}
		part := p[4 : 4+n]
		p = p[4+n:]
		return part
	}
	var historyJSON []byte
	count := 0
	if version == 1 {
		historyJSON, p = p, nil
	} else {
		historyJSON = readSection()
		if len(p) < 4 {
			return h, nil, invalidCheckpoint
		}
		count = int(binary.LittleEndian.Uint32(p))
		p = p[4:]
	}
	if json.Unmarshal(historyJSON, &h) != nil || h.History == nil || h.Usage == nil || len(h.History) > 1024 {
		return h, nil, invalidCheckpoint
	}
	meta, err := ParseCheckpointMeta(h.Meta)
	if err != nil {
		return h, nil, invalidCheckpoint
	}
	h.restoredMeta = meta
	used := 0
	msgs, err := h.decodeTurns(version, images, func(index int) []byte {
		if index != used || used >= count {
			return nil
		}
		used++
		return readSection()
	})
	if err != nil {
		return h, nil, err
	}
	if used != count || len(p) != 0 {
		return h, nil, invalidCheckpoint
	}
	for _, v := range []*int64{h.Usage.Input, h.Usage.Output, h.Usage.CacheRead, h.Usage.CacheWrite, h.Usage.Reasoning} {
		if v != nil && *v < 0 {
			return h, nil, invalidCheckpoint
		}
	}
	return h, msgs, nil
}

func (h *engineHistory) decodeTurns(version uint32, images *checkpointImageResolver, readBlob func(int) []byte) ([]model.Message, error) {
	var msgs []model.Message
	calls := map[string]model.Call{}
	for i, t := range h.History {
		if t.Kind == "compacted_summary" {
			if i != 0 || t.CompactedSummary == nil {
				return nil, invalidCheckpoint
			}
			c := Checkpoint{Folded: true, Notes: t.Summary, FX: &fxCheckpoint{PortableCounts: &compactionCounts{t.Removed, t.Compactions}}}
			if err := c.restoreFXReplay(); err != nil {
				return nil, err
			}
			h.checkpoints = []Checkpoint{c}
			continue
		}
		if t.Kind == "interrupted" {
			if c := t.Call; c != nil {
				c.Arguments, _ = savedToolArguments(c.Arguments, c.ProviderResult != nil)
			}
			if err := t.validateInterruption(); err != nil {
				return nil, err
			}
			if t.Execution == nil {
				t.Execution = &checkpointExecution{Version: 1, Steps: []checkpointStep{}, Files: []json.RawMessage{}}
			}
		} else if t.Kind != "assistant" || t.Assistant == nil || t.checkpointInterruption != nil {
			return nil, invalidCheckpoint
		}
		if t.User == nil || t.Execution == nil || t.User.Text == nil || t.User.Images == nil {
			return nil, invalidCheckpoint
		}
		execution := t.Execution
		if execution.Version < 1 || execution.Version > 14 || (execution.Version >= 11 && version < 4) || execution.Steps == nil || execution.Files == nil {
			return nil, unsupportedHistory
		}
		u := model.Message{Role: "user", Content: *t.User.Text}
		files, err := decodeFileEvidence(execution.Files, true)
		if err != nil {
			return nil, invalidCheckpoint
		}
		u.FileEvidence = &files
		if execution.Version >= 11 && execution.Notes == nil || execution.Version < 11 && execution.Notes != nil || execution.Version < 12 && execution.Runtime != nil {
			return nil, invalidCheckpoint
		}
		if err := execution.restoreTurnSettings(&u); err != nil {
			return nil, err
		}
		if execution.Version >= 12 {
			if json.Unmarshal(execution.Runtime, &u.RuntimeBlocks) != nil || execution.Version == 12 && u.RuntimeBlocks == nil {
				return nil, invalidCheckpoint
			}
			u.RuntimeBase = strings.Join(u.RuntimeBlocks, "\n\n")
		}
		for _, im := range t.User.Images {
			if im.Dropped {
				if version < 3 || im.ID <= 0 || im.Ref != "" || im.Size != nil || im.Blob != nil || im.Snapshot != nil || (len(im.Inline) > 0 && string(im.Inline) != "null") || im.Digest == nil || !validArtifactDigest(*im.Digest) || !attachment.SupportedImageType(im.Type) {
					return nil, invalidCheckpoint
				}
				u.Images = append(u.Images, model.Image{Name: im.Path, ID: im.ID, MediaType: im.Type, SourceRef: string(im.Source), DroppedDigest: *im.Digest})
				continue
			}
			if im.Ref != "" || im.Size != nil {
				if im.ID <= 0 || im.Blob != nil || im.Digest == nil || im.Ref != *im.Digest {
					return nil, invalidCheckpoint
				}
				img, err := images.describe(im.Ref, im.Size, im.Type)
				if err != nil {
					return nil, err
				}
				img.ID, img.SourceRef, img.Name = im.ID, string(im.Source), im.Path
				u.Images = append(u.Images, img)
				continue
			}
			if im.Digest == nil {
				if im.Source == "" || im.ID <= 0 || im.Inline != nil || im.Blob != nil || im.Snapshot != nil || !attachment.SupportedImageType(im.Type) {
					return nil, invalidCheckpoint
				}
				u.Images = append(u.Images, model.Image{ID: im.ID, Name: im.Path, MediaType: im.Type, SourceRef: string(im.Source)})
				continue
			}
			var raw []byte
			if im.Blob != nil {
				if version == 1 || readBlob == nil || im.Inline != nil {
					return nil, invalidCheckpoint
				}
				raw = readBlob(*im.Blob)
				if raw == nil {
					return nil, invalidCheckpoint
				}
			} else {
				var inline jsonwire.DurableText
				if im.Snapshot != nil || json.Unmarshal(im.Inline, &inline) != nil {
					return nil, invalidCheckpoint
				}
				raw = []byte(inline)
			}
			sum := sha256.Sum256(raw)
			img, err := attachment.ImageFromBytes(im.Path, raw)
			if err != nil || im.ID <= 0 || img.MediaType != im.Type || *im.Digest != hex.EncodeToString(sum[:]) {
				return nil, invalidCheckpoint
			}
			img.ID, img.SourceRef = im.ID, string(im.Source)
			u.Images = append(u.Images, img)
		}
		msgs = append(msgs, u)
		boundaries := []int{len(msgs) - 1}
		steers, err := execution.steeringByStep()
		if err != nil {
			return nil, err
		}
		for stepIndex, step := range execution.Steps {
			msgs = appendCheckpointSteering(msgs, steers[stepIndex])
			batch, ops, err := step.messages(calls, images)
			if err != nil {
				return nil, err
			}
			msgs = append(msgs, batch...)
			h.operations = append(h.operations, ops...)
			boundaries = append(boundaries, len(msgs)-1)
		}
		msgs = appendCheckpointSteering(msgs, steers[len(execution.Steps)])
		if execution.Notes != nil {
			prev := -1
			for _, note := range *execution.Notes {
				if note.After == nil || *note.After < 0 || *note.After < prev || *note.After >= len(boundaries) || note.Sources == nil {
					return nil, invalidCheckpoint
				}
				for _, src := range note.Sources {
					if src.Path == "" {
						return nil, invalidCheckpoint
					}
				}
				boundary := &msgs[boundaries[*note.After]]
				boundary.BoundaryNotes = append(boundary.BoundaryNotes, note.BoundaryNote)
				prev = *note.After
			}
		}
		if t.Kind == "interrupted" {
			if err := t.restoreInterruption(&msgs, boundaries[0], &h.operations, calls); err != nil {
				return nil, err
			}
			continue
		}
		reply := model.Message{Role: "assistant", Content: *t.Assistant}
		if err := restoreCheckpointReplay(t.Replay, &reply); err != nil {
			return nil, err
		}
		msgs = append(msgs, reply)
	}
	return msgs, nil
}

func (s *Session) RestoreEngineCheckpoint(data []byte) error {
	return s.RestoreEngineCheckpointWithImages(data, nil)
}

func (s *Session) RestoreEngineCheckpointWithImages(data []byte, readImage func(string) ([]byte, error)) error {
	s.mu.Lock()
	window := s.imageWindow
	s.mu.Unlock()
	h, msgs, err := decodeEngineHistoryWithImages(data, readImage, window)
	if err != nil {
		return err
	}
	return s.installHistory(h, msgs, nil, nil)
}

func (s *Session) installHistory(h engineHistory, msgs []model.Message, open *journalOpenTurn, inputs []journalInput) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	next := s.state
	if len(next.Messages)+len(next.Operations) > 0 || len(next.Checkpoints) > 0 || len(next.PendingFollowUps) > 0 || next.SuspendedSystem != nil {
		return errors.New("checkpoint requires an empty session")
	}
	next.Interrupted = len(h.History) > 0 && h.History[len(h.History)-1].Kind == "interrupted"
	next.ImportedCheckpointMeta = nil
	if h.restoredMeta != (CheckpointMeta{}) {
		next.ImportedCheckpointMeta = &h.restoredMeta
	}
	next.ImportedLastTurnID = h.lastClosedID
	next.Checkpoints = h.checkpoints
	next.Messages, next.ImportedUsage, next.Operations = msgs, h.Usage, h.operations
	if open != nil {
		next.Operations = append(next.Operations, open.operations...)
		next.Interrupted = false
		next.TurnYielded = open.yielded
		next.TurnRunning = !open.yielded
		next.SuspendedSystem = new(string)
		next.TurnCrashes = open.crashes
	}
	for _, input := range inputs {
		if input.consumed {
			continue
		}
		if input.Kind == "follow_up" {
			next.PendingFollowUps = append(next.PendingFollowUps, FollowUp{ID: input.ID, Text: input.Text})
		} else if open != nil {
			next.PendingHostSteers = append(next.PendingHostSteers, HostSteer{TurnID: open.messages[0].ClientTurnID, ID: input.ID, Text: input.Text})
		}
	}
	return s.save(next)
}

func (e *checkpointExecution) addBoundaryNotes(m model.Message) {
	if m.RuntimeUpdate == "" && len(m.BoundaryNotes) == 0 {
		return
	}
	if e.Notes == nil {
		e.Notes = &[]checkpointNote{}
	}
	e.Version = max(e.Version, 11)
	after := len(e.Steps)
	for _, note := range m.BoundaryNotes {
		*e.Notes = append(*e.Notes, checkpointNote{BoundaryNote: note, After: &after})
	}
	if m.RuntimeUpdate != "" {
		note := model.BoundaryNote{Text: runtimeUpdateMessage(m.RuntimeUpdate).Content, Sources: []model.NoteSource{}}
		*e.Notes = append(*e.Notes, checkpointNote{BoundaryNote: note, After: &after})
	}
}
