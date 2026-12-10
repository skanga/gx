package session

import (
	"encoding/binary"
	"encoding/json"
	"errors"
	"unicode/utf8"

	"gx/internal/model"
)

var invalidJournalSnapshot = errors.New("invalid journal snapshot")

// ErrNewerEngineFormat identifies a checkpoint or journal snapshot from a newer engine.
var ErrNewerEngineFormat = errors.New("saved state was written by a newer fx")

type journalOpenTurn struct {
	messages   []model.Message
	operations []Operation
	crashes    uint8
}

// RestoreJournalSnapshot installs the history and yielded turn together. The
// snapshot covers a journal prefix; replay of later records is a separate step.
func (s *Session) RestoreJournalSnapshot(data []byte, readImage func(string) ([]byte, error)) error {
	const header = 22
	if len(data) < header || len(data) > maxEngineCheckpoint || string(data[:4]) != "FXSN" {
		return invalidJournalSnapshot
	}
	version := data[4]
	if version > 4 {
		return ErrNewerEngineFormat
	}
	seq, turn := binary.LittleEndian.Uint64(data[5:]), binary.LittleEndian.Uint64(data[13:])
	const maxPosition = 1<<53 - 1
	n := int(data[21])
	if version == 0 || seq == 0 || seq > maxPosition || turn == 0 || turn > maxPosition || n > 128 || n > len(data)-header || !utf8.Valid(data[header:header+n]) {
		return invalidJournalSnapshot
	}
	lastID := string(data[header : header+n])
	rest := data[header+n:]
	images := checkpointImageResolver{named: version >= 3, readImage: readImage, descriptors: make(map[string]checkpointImageDescriptor)}
	var open *journalOpenTurn
	if version > 1 {
		if len(rest) < 4 {
			return invalidJournalSnapshot
		}
		length := uint64(binary.LittleEndian.Uint32(rest))
		if length == 0 || length > uint64(len(rest)-4) {
			return invalidJournalSnapshot
		}
		var err error
		open, err = decodeJournalOpenTurn(rest[4:4+length], version, &images)
		if err != nil {
			return err
		}
		rest = rest[4+length:]
	}
	s.mu.Lock()
	window := s.imageWindow
	s.mu.Unlock()
	h, msgs, err := parseEngineHistory(rest, &images)
	if err != nil {
		return err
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
	if open != nil {
		known := make(map[string]bool, len(h.operations))
		for _, op := range h.operations {
			known[op.Call.ID] = true
		}
		for _, op := range open.operations {
			if known[op.Call.ID] {
				return invalidJournalSnapshot
			}
		}
		msgs = append(msgs, open.messages...)
	}
	if err := images.load(msgs); err != nil {
		return err
	}
	return s.installHistory(h, msgs, open)
}

func decodeJournalOpenTurn(raw []byte, version byte, images *checkpointImageResolver) (*journalOpenTurn, error) {
	var envelope struct {
		TurnID   json.RawMessage
		Crashes  json.RawMessage
		Progress json.RawMessage
	}
	if json.Unmarshal(raw, &envelope) != nil {
		return nil, invalidJournalSnapshot
	}
	var id string
	if envelope.TurnID != nil && (json.Unmarshal(envelope.TurnID, &id) != nil || id == "" || len(id) > 128) {
		return nil, invalidJournalSnapshot
	}
	var open journalOpenTurn
	if envelope.Crashes != nil && (string(envelope.Crashes) == "null" || json.Unmarshal(envelope.Crashes, &open.crashes) != nil) {
		return nil, invalidJournalSnapshot
	}
	saved, err := parseLegacyRecovery(envelope.Progress)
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
	if progress.ToolState == "uncertain" {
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
