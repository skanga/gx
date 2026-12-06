package session

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// inspectLegacyText reads the v1 event log without modifying the old session.
// Each terminal event commits a turn. A pending prompt is absent from history.
func inspectLegacyText(root, id string, tail int) (Detail, error) {
	var result Detail
	if !sessionIDPattern.MatchString(id) || strings.HasPrefix(id, ".") || strings.EqualFold(id, "v2") {
		return result, os.ErrNotExist
	}
	base, err := sessionCatalogDir(root)
	if err != nil {
		return result, err
	}
	dir := filepath.Join(base, id)
	if err := checkStoreDirectory(dir); err != nil {
		return result, err
	}
	header, err := openSnapshotFile(filepath.Join(dir, "session.json"))
	if err != nil {
		return result, err
	}
	defer header.Close()
	var meta struct {
		Version  int    `json:"schema_version"`
		ID       string `json:"id"`
		Child    bool   `json:"subagent_child"`
		Created  int64  `json:"created_at_ms"`
		Updated  int64  `json:"updated_at_ms"`
		Language string `json:"conversation_language"`
	}
	decoder := json.NewDecoder(header)
	if decoder.Decode(&meta) != nil || decoder.Decode(new(json.RawMessage)) != io.EOF || meta.ID != id {
		return result, ErrInvalidSessionFormat
	}
	if meta.Version != 4 {
		return result, ErrUnsupportedVersion
	}
	if meta.Child {
		return result, os.ErrNotExist
	}
	f, err := openSnapshotFile(filepath.Join(dir, "events.jsonl"))
	if errors.Is(err, os.ErrNotExist) {
		return result, fmt.Errorf("session %s is corrupt; run `gx session recover %s`", id, id)
	}
	if err != nil {
		return result, err
	}
	defer f.Close()
	result = Detail{ID: id, Kind: "session_detail", Created: meta.Created, Updated: meta.Updated, Language: meta.Language, History: []InspectTurn{}}
	lines := bufio.NewReader(f)
	var turn *InspectTurn
	for seq := 1; ; seq++ {
		var record struct {
			Version int `json:"schema_version"`
			Seq     int
			Event   map[string]json.RawMessage
		}
		line, err := lines.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return Detail{}, err
		}
		if !json.Valid(line) {
			return Detail{}, fmt.Errorf("session %s can't be read: events.jsonl line %d is not valid JSON; run `gx doctor`", id, seq)
		}
		if json.Unmarshal(line, &record) != nil || record.Version < 1 || record.Version > 3 || len(record.Event) != 1 {
			return Detail{}, fmt.Errorf("session %s can't be read: events.jsonl line %d is not a valid event; run `gx doctor`", id, seq)
		}
		if record.Seq != seq {
			return Detail{}, fmt.Errorf("session %s can't be read: events.jsonl line %d is out of order; run `gx doctor`", id, seq)
		}
		for name, data := range record.Event {
			switch name {
			case "user":
				var user TurnUser
				if turn != nil || json.Unmarshal(data, &user) != nil || user.Images == nil {
					return Detail{}, ErrInvalidSessionFormat
				}
				turn = &InspectTurn{Kind: "assistant", User: user}
			case "assistant":
				var reply struct{ Text *string }
				if turn == nil || turn.Assistant != nil || json.Unmarshal(data, &reply) != nil || reply.Text == nil {
					return Detail{}, ErrInvalidSessionFormat
				}
				turn.Assistant = reply.Text
			case "turn_completed":
				var done struct{ Files []FileEvidence }
				if turn == nil || turn.Assistant == nil || json.Unmarshal(data, &done) != nil || done.Files == nil {
					return Detail{}, ErrInvalidSessionFormat
				}
				turn.Execution = &TurnExecution{SchemaVersion: 3, Files: done.Files, Steps: []InspectStep{}, Steering: []InspectSteering{}}
				result.History = append(result.History, *turn)
				turn = nil
			case "interrupted":
				var interrupted struct {
					Partial *string `json:"partial_text"`
				}
				if turn == nil || json.Unmarshal(data, &interrupted) != nil {
					return Detail{}, ErrInvalidSessionFormat
				}
				turn.Kind, turn.Assistant = "interrupted", interrupted.Partial
				turn.InterruptedTools = &InterruptedTools{Completed: []string{}}
				result.History = append(result.History, *turn)
				turn = nil
			default:
				return Detail{}, ErrUnsupportedVersion
			}
		}
	}
	result.trimHistory(tail)
	return result, nil
}
