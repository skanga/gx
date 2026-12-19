package session

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"unicode/utf8"

	"gx/internal/model"
)

var invalidJournalSnapshot = errors.New("Invalid libfx journal")
var journalTooManyTurns = errors.New("libfx journal holds more than 1024 turns")

// ErrNewerEngineFormat identifies a checkpoint or journal snapshot from a newer engine.
var ErrNewerEngineFormat = errors.New("saved state was written by a newer fx")

type journalOpenTurn struct {
	messages   []model.Message
	operations []Operation
	yielded    bool
	crashes    uint8
}

// RestoreJournalSnapshot installs the history and yielded turn together. The
// snapshot covers a journal prefix; replay of later records is a separate step.
func (s *Session) RestoreJournalSnapshot(data []byte, readImage func(string) ([]byte, error)) error {
	return s.RestoreJournal(data, nil, readImage)
}

// RestoreJournal atomically installs a snapshot and the journal records following it.
func (s *Session) RestoreJournal(data []byte, records [][]byte, readImage func(string) ([]byte, error)) error {
	_, err := s.OpenJournal(data, records, readImage)
	return err
}

// OpenJournal restores the journal and returns the number of entries in the folded history.
func (s *Session) OpenJournal(data []byte, records [][]byte, readImage func(string) ([]byte, error)) (int, error) {
	tail := journalTail{turn: 1}
	var rest []byte
	var lastID string
	var version byte
	var err error
	if data != nil || len(records) == 0 {
		rest, lastID, version, err = tail.readSnapshot(data)
		if err != nil {
			return 0, err
		}
	}
	images := checkpointImageResolver{named: version >= 3, readImage: readImage, descriptors: make(map[string]checkpointImageDescriptor)}
	if err := tail.replay(records); err != nil {
		return 0, err
	}
	images.named = images.named || tail.named
	var open *journalOpenTurn
	if tail.open.Progress != nil {
		var err error
		open, err = decodeJournalOpenTurn(tail.open, max(version, tail.progressVersion), &images, len(tail.calls) > 0)
		if err != nil {
			return 0, err
		}
		open.yielded = tail.yielded
		if err := tail.addOutstanding(open, &images); err != nil {
			return 0, err
		}
	}
	s.mu.Lock()
	window := s.imageWindow
	s.mu.Unlock()
	var h engineHistory
	var msgs []model.Message
	if rest != nil {
		h, msgs, err = parseEngineHistory(rest, &images)
		if err != nil {
			return 0, err
		}
	}
	images.named = version >= 3 || tail.named
	for _, edit := range tail.history {
		if edit.replace {
			h.History, h.operations, h.checkpoints, msgs = nil, nil, nil, nil
		}
		if len(h.History)+len(edit.turns) > 1024 {
			return 0, journalTooManyTurns
		}
		extra := engineHistory{History: edit.turns}
		more, err := extra.decodeTurns(4, &images, nil)
		if err != nil {
			return 0, err
		}
		if len(extra.checkpoints) > 0 {
			if len(h.History) != 0 {
				return 0, unsupportedHistory
			}
			h.checkpoints = extra.checkpoints
		}
		h.History = append(h.History, edit.turns...)
		h.operations = append(h.operations, extra.operations...)
		msgs = append(msgs, more...)
	}
	if tail.lastID != nil {
		lastID = *tail.lastID
	}

	window.applyWithDescriptors(msgs, false, images.descriptors)
	h.lastClosedID = lastID
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "user" {
			msgs[i].ClientTurnID = lastID
			h.lastClosedID = ""
			break
		}
	}
	known := make(map[string]bool, len(h.operations))
	for _, op := range h.operations {
		if known[op.Call.ID] {
			return 0, invalidJournalSnapshot
		}
		known[op.Call.ID] = true
	}
	if open != nil {
		for _, op := range open.operations {
			if known[op.Call.ID] {
				return 0, invalidJournalSnapshot
			}
			known[op.Call.ID] = true
		}
		msgs = append(msgs, open.messages...)
	}
	if err := images.load(msgs); err != nil {
		return 0, err
	}
	if err := s.installHistory(h, msgs, open, tail.inputs); err != nil {
		return 0, err
	}
	return len(h.History), nil
}

func (tail *journalTail) readSnapshot(data []byte) ([]byte, string, byte, error) {
	const header = 22
	if len(data) < header || len(data) > maxEngineCheckpoint || string(data[:4]) != "FXSN" {
		return nil, "", 0, invalidJournalSnapshot
	}
	version := data[4]
	if version > 4 {
		return nil, "", 0, ErrNewerEngineFormat
	}
	seq, turn := binary.LittleEndian.Uint64(data[5:]), binary.LittleEndian.Uint64(data[13:])
	const maxPosition = 1<<53 - 1
	n := int(data[21])
	if version == 0 || seq == 0 || seq > maxPosition || turn == 0 || turn > maxPosition || n > 128 || n > len(data)-header || !utf8.Valid(data[header:header+n]) {
		return nil, "", 0, invalidJournalSnapshot
	}
	lastID := string(data[header : header+n])
	rest := data[header+n:]

	tail.seq, tail.turn, tail.yielded = seq, turn, true
	if version > 1 {
		if len(rest) < 4 {
			return nil, "", 0, invalidJournalSnapshot
		}
		length := uint64(binary.LittleEndian.Uint32(rest))
		if length == 0 || length > uint64(len(rest)-4) {
			return nil, "", 0, invalidJournalSnapshot
		}
		if json.Unmarshal(rest[4:4+length], &tail.open) != nil || tail.open.Progress == nil {
			return nil, "", 0, invalidJournalSnapshot
		}
		rest = rest[4+length:]
	}
	return rest, lastID, version, nil
}

type journalEnvelope struct {
	TurnID   json.RawMessage
	Crashes  json.RawMessage
	Progress json.RawMessage
}

func decodeJournalOpenTurn(envelope journalEnvelope, version byte, images *checkpointImageResolver, announced bool) (*journalOpenTurn, error) {
	var id string
	if envelope.TurnID != nil && (json.Unmarshal(envelope.TurnID, &id) != nil || id == "" || len(id) > 128) {
		return nil, invalidJournalSnapshot
	}
	var open journalOpenTurn
	if envelope.Crashes != nil && (string(envelope.Crashes) == "null" || json.Unmarshal(envelope.Crashes, &open.crashes) != nil) {
		return nil, invalidJournalSnapshot
	}
	saved, err := parseLegacyRecovery(envelope.Progress, recoveryValidatedSnapshot)
	if err != nil || saved.historyOnly {
		return nil, invalidJournalSnapshot
	}
	var progress struct {
		User      *checkpointUser
		Execution *checkpointExecution
		ToolState string `json:"tool_state"`
	}
	if json.Unmarshal(envelope.Progress, &progress) != nil {
		return nil, invalidJournalSnapshot
	}
	// A snapshot contains no tool intents. A response whose calls never
	// reached the journal cannot carry its tentative assistant text forward.
	partial := saved.partial
	if progress.ToolState == "uncertain" && !announced {
		partial = ""
	}
	turn := checkpointTurn{Kind: "assistant", User: progress.User, Execution: progress.Execution, Assistant: &partial}
	h := engineHistory{History: []checkpointTurn{turn}}
	msgs, err := h.decodeTurns(uint32(version), images, nil)
	if err != nil {
		return nil, err
	}
	msgs = msgs[:len(msgs)-1]
	msgs[len(msgs)-1].InterruptedReply = partial
	msgs[0].ClientTurnID = id
	msgs[0].OpensPromptTurn = true
	open.messages, open.operations = msgs, h.operations
	return &open, nil
}
