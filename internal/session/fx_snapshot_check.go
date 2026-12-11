package session

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
)

type fxSnapshotInterruption struct {
	Turn   uint64 `json:"turn"`
	Reason string `json:"reason"`
}

type fxSnapshotChild struct {
	ID      string          `json:"id"`
	WorkID  string          `json:"work_id"`
	Open    *bool           `json:"open"`
	Seq     uint64          `json:"seq"`
	Outcome *string         `json:"outcome"`
	Spawn   json.RawMessage `json:"spawn_data"`
	Finish  json.RawMessage `json:"finish_data"`
}

func (c *fxSnapshotChild) UnmarshalJSON(raw []byte) error {
	var id, work *string
	var seq *uint64
	if !decodeFXFields(raw, map[string]any{
		"id": &id, "work_id": &work, "seq": &seq, "open": &c.Open, "outcome": &c.Outcome, "spawn_data": &c.Spawn, "finish_data": &c.Finish,
	}) || id == nil || work == nil || seq == nil || c.Open == nil {
		return ErrInvalidSessionFormat
	}
	if c.Outcome != nil && !slices.Contains([]string{"ok", "failed", "cancelled", "interrupted", "lost"}, *c.Outcome) {
		return ErrInvalidSessionFormat
	}
	c.ID, c.WorkID, c.Seq = *id, *work, *seq
	return nil
}

type fxSnapshotState struct {
	Open            *uint64                 `json:"open_turn"`
	Last            uint64                  `json:"last_turn"`
	Committed       uint64                  `json:"committed"`
	Interrupted     uint64                  `json:"interrupted"`
	LastInterrupted *fxSnapshotInterruption `json:"last_interrupted"`
	Children        []fxSnapshotChild       `json:"children"`
	Compaction      *uint64                 `json:"last_compaction_seq"`
	Offset          *int64                  `json:"compaction_offset"`
}

type fxSnapshotFold struct {
	state      fxSnapshotState
	childIndex map[string]int
	settings   map[string]json.RawMessage
	forkSeq    uint64
}

var fxSnapshotKeys = []string{"prefs", "title", "permissions", "usage", "workspace", "language", "client_prompt", "tool_identities", "moved_files", "compaction_records", "v1_source"}

// Snapshots describe state immediately before their own line. They do not
// change the independent fold used to verify later snapshots.
func (f *fxSnapshotFold) observe(r fxRecord) error {
	s := &f.state
	switch r.Kind {
	case "session_created":
		s.Children = []fxSnapshotChild{}
		if r.ForkedFrom != nil {
			f.forkSeq = r.ForkedFrom.Seq
		}
	case "set":
		if !slices.Contains(fxSnapshotKeys, r.Key) || len(r.Value) == 0 {
			return ErrInvalidSessionFormat
		}
		if f.settings == nil {
			f.settings = make(map[string]json.RawMessage)
		}
		f.settings[r.Key] = r.Value
	case "turn_started":
		turn := r.Turn
		s.Open = &turn
		s.Last = max(s.Last, turn)
	case "turn_committed":
		s.Open = nil
		s.Committed++
	case "turn_interrupted":
		s.Open = nil
		s.Interrupted++
		s.LastInterrupted = &fxSnapshotInterruption{r.Turn, r.Reason}
	case "compacted":
		seq, offset := r.Seq, r.offset
		s.Compaction, s.Offset = &seq, &offset
	case "child_spawned", "child_finished":
		if r.Seq <= f.forkSeq {
			break
		}
		i, known := f.childIndex[r.Child]
		open := r.Kind == "child_spawned"
		if open {
			if !known {
				if f.childIndex == nil {
					f.childIndex = make(map[string]int)
				}
				i = len(s.Children)
				f.childIndex[r.Child] = i
				s.Children = append(s.Children, fxSnapshotChild{ID: r.Child})
			}
			s.Children[i].WorkID, s.Children[i].Spawn = r.WorkID, r.Data
		} else {
			if !known || !*s.Children[i].Open || s.Children[i].WorkID != r.WorkID {
				break
			}
			outcome := r.Outcome
			s.Children[i].Outcome, s.Children[i].Finish = &outcome, r.Data
		}
		s.Children[i].Open, s.Children[i].Seq = &open, r.Seq
	case "snapshot":
		if r.CoversSeq == nil || !f.matches(r.State, r.Seq <= f.forkSeq) {
			return ErrInvalidSessionFormat
		}
	}
	return nil
}

func (f *fxSnapshotFold) matches(raw json.RawMessage, inherited bool) bool {
	var saved fxSnapshotState
	var last, committed, interrupted *uint64
	fields := map[string]any{
		"last_turn": &last, "committed": &committed, "interrupted": &interrupted,
		"last_interrupted": &saved.LastInterrupted, "open_turn": &saved.Open, "children": &saved.Children,
		"compaction_offset": &saved.Offset, "last_compaction_seq": &saved.Compaction,
	}
	values := make([]json.RawMessage, len(fxSnapshotKeys))
	for i, key := range fxSnapshotKeys {
		fields[key] = &values[i]
	}
	if !decodeFXFields(raw, fields) || saved.Children == nil || last == nil || committed == nil || interrupted == nil {
		return false
	}
	saved.Last, saved.Committed, saved.Interrupted = *last, *committed, *interrupted
	for i, key := range fxSnapshotKeys {
		if !bytes.Equal(values[i], f.settings[key]) {
			return false
		}
	}
	if inherited {
		saved.Children = saved.Children[:0]
	}
	return reflect.DeepEqual(saved, f.state)
}
