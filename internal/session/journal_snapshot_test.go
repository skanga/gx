package session

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
	"slices"
	"testing"

	"gx/internal/model"
)

// The local fx WASM SDK wrote these FXSN fixtures after a completed turn and
// after the next turn yielded with a committed lookup result.
func TestJournalSnapshotsFromFX(t *testing.T) {
	for _, id := range []string{"closed-one", "open-two"} {
		t.Run(id, func(t *testing.T) {
			data, err := os.ReadFile("testdata/journal-" + id + ".fxsn")
			requireOK(t, err)
			root, repo := t.TempDir(), t.TempDir()
			s := newSession(t, root, repo)
			requireOK(t, s.RestoreJournalSnapshot(data, nil))
			requireOK(t, s.Close())
			reopened, err := OpenID(root, repo, s.ID())
			requireOK(t, err)
			defer reopened.Close()
			open, pending, last := reopened.ClientTurns()
			if last != "closed-one" || pending != (id == "open-two") || pending && open != id {
				t.Fatalf("open=%q pending=%t last=%q", open, pending, last)
			}
			if pending && (len(reopened.Operations()) != 1 || reopened.Operations()[0].Result != "saved lookup result" || reopened.StoppedBeforeFinish()) {
				t.Fatal("missing completed lookup or incorrect crash state")
			}
		})
	}
}

func TestJournalSnapshotMalformedLeavesSessionFresh(t *testing.T) {
	original, err := os.ReadFile("testdata/journal-open-two.fxsn")
	requireOK(t, err)
	s := NewEphemeral(t.TempDir())
	for _, damage := range []func([]byte){
		func(b []byte) { b[4] = 5 },
		func(b []byte) { binary.LittleEndian.PutUint64(b[5:], 1<<53) },
		func(b []byte) { binary.LittleEndian.PutUint64(b[13:], 0) },
		func(b []byte) { b[21] = 129 },
		func(b []byte) { binary.LittleEndian.PutUint32(b[22+int(b[21]):], ^uint32(0)) },
		func(b []byte) { b[len(b)-1] ^= 1 },
	} {
		data := append([]byte(nil), original...)
		damage(data)
		if s.RestoreJournalSnapshot(data, nil) == nil {
			t.Fatal("accepted malformed snapshot")
		}
		if len(s.Messages()) != 0 || s.HasPendingTurn() {
			t.Fatal("failed restore altered session")
		}
	}
	requireOK(t, s.Append(model.Message{Role: "user", Content: "existing prompt"}))
	if s.RestoreJournalSnapshot(original, nil) == nil || len(s.Messages()) != 1 {
		t.Fatal("overwrote existing session")
	}
}

// The same digest occurs in the closed history and in the yielded prompt.
func TestJournalSnapshotLoadsOnlyRetainedImages(t *testing.T) {
	data, err := os.ReadFile("testdata/journal-open-image.fxsn")
	requireOK(t, err)
	pixels, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jP0cAAAAASUVORK5CYII=")
	requireOK(t, err)
	digest := sha256.Sum256(pixels)
	for _, limit := range []int{len(pixels), len(pixels) - 1} {
		s := NewEphemeral(t.TempDir())
		s.SetImageWindow(ImageWindow{Images: 1, Bytes: limit})
		reads := 0
		read := func(name string) ([]byte, error) {
			reads++
			if name != hex.EncodeToString(digest[:]) {
				t.Errorf("unexpected image %q", name)
			}
			return pixels, nil
		}
		requireOK(t, s.RestoreJournalSnapshot(data, read))
		var images []model.Image
		for _, m := range s.Messages() {
			images = append(images, m.Images...)
		}
		if reads != 1 || len(images) != 2 || (images[0].Base64 == "") != (limit < len(pixels)) || images[1].Base64 == "" {
			t.Fatalf("budget %d: reads %d, stored images %+v", limit, reads, images)
		}
	}
	corrupt := append([]byte(nil), data...)
	corrupt[len(corrupt)-1] ^= 1
	s := NewEphemeral(t.TempDir())
	if err := s.RestoreJournalSnapshot(corrupt, func(string) ([]byte, error) { t.Fatal("queried image store for corrupt snapshot"); return nil, nil }); err == nil {
		t.Fatal("accepted corrupt snapshot")
	}
}

// Each damaged suffix follows a genuine fx intent. Validation must finish
// before the fresh session acquires history or a pending tool operation.
func TestInvalidJournalTailLeavesSessionFresh(t *testing.T) {
	raw, err := os.ReadFile("testdata/journal-lookup.json")
	requireOK(t, err)
	var events []json.RawMessage
	requireOK(t, json.Unmarshal(raw, &events))
	snapshot, err := os.ReadFile("testdata/journal-closed-one.fxsn")
	requireOK(t, err)
	for _, suffix := range []string{
		`{"v":2,"seq":9,"turn":2,"type":"turn_yielded"}`,
		`{"v":2,"seq":8,"turn":1,"type":"turn_yielded"}`,
		`{"v":2,"seq":8,"turn":2,"type":"turn_progress","base":5,"data":null}`,
		`{"v":2,"seq":8,"turn":2,"type":"tool_result","data":{"id":"saved-lookup","name":"lookup","status":"success"}}`,
		`{"v":6,"seq":8,"turn":2,"type":"turn_yielded"}`,
	} {
		record, err := json.Marshal(map[string]any{"format": "libfx-journal-v1", "events": append(events[4:7:7], json.RawMessage(suffix))})
		requireOK(t, err)
		s := NewEphemeral(t.TempDir())
		if s.RestoreJournal(snapshot, [][]byte{record}, nil) == nil || s.HasPendingTurn() || len(s.Messages()) != 0 || len(s.Operations()) != 0 {
			t.Fatalf("damaged suffix accepted or partially applied: %s", suffix)
		}
	}
}

func journalRecord(t *testing.T, events ...map[string]any) []byte {
	t.Helper()
	raw, err := json.Marshal(map[string]any{"format": "libfx-journal-v1", "events": events})
	requireOK(t, err)
	return raw
}

func TestJournalInputLifetime(t *testing.T) {
	data, err := os.ReadFile("testdata/journal-open-two.fxsn")
	requireOK(t, err)
	seq := binary.LittleEndian.Uint64(data[5:])
	event := func(offset int, kind string, body any) map[string]any {
		e := map[string]any{"v": 1, "seq": seq + uint64(offset), "turn": 2, "type": kind}
		if body != nil {
			e["data"] = body
		}
		return e
	}
	accepted := func(i int, id, kind string) map[string]any {
		return event(i, "input_accepted", map[string]string{"id": id, "text": id + " text", "kind": kind})
	}
	records := []map[string]any{accepted(1, "later", "follow_up"), accepted(2, "drop", "steer"), event(3, "input_withdrawn", map[string]string{"id": "drop"}), accepted(4, "kept", "steer")}
	for _, closed := range []bool{false, true} {
		s := newSession(t, t.TempDir(), t.TempDir())
		tail := slices.Clone(records)
		if closed {
			tail = append(tail, event(5, "turn_progress_cleared", nil))
		}
		requireOK(t, s.RestoreJournal(data, [][]byte{journalRecord(t, tail...)}, nil))
		if s.NextFollowUp() != (FollowUp{ID: "later", Text: "later text"}) {
			t.Fatal("lost queued follow-up")
		}
		var want []HostSteer
		if !closed {
			want = []HostSteer{{TurnID: "open-two", ID: "kept", Text: "kept text"}}
		}
		if !slices.Equal(s.HostSteers(), want) {
			t.Fatalf("closed=%t steers=%v", closed, s.HostSteers())
		}
		requireOK(t, s.Close())
	}
	for _, bad := range []map[string]any{accepted(5, "later", "steer"), event(5, "input_withdrawn", map[string]string{"id": "drop"}), event(5, "input_withdrawn", map[string]string{"id": "unknown"}), accepted(5, "bad", "invalid")} {
		s := NewEphemeral(t.TempDir())
		if s.RestoreJournal(data, [][]byte{journalRecord(t, append(slices.Clone(records), bad)...)}, nil) == nil || len(s.Messages()) > 0 || s.NextFollowUp().ID != "" {
			t.Fatalf("invalid event changed session: %v", bad)
		}
	}
}

func TestJournalCompactedHistory(t *testing.T) {
	data, err := os.ReadFile("testdata/engine-v2-compacted.fxcp")
	requireOK(t, err)
	h, _, err := parseEngineHistory(data, &checkpointImageResolver{})
	requireOK(t, err)
	if len(h.History) < 2 || h.History[0].Kind != "compacted_summary" {
		t.Fatal("expected an fx summary and retained history")
	}
	snapshot, err := os.ReadFile("testdata/journal-closed-one.fxsn")
	requireOK(t, err)
	for _, kind := range []string{"history_replaced", "turn_committed"} {
		var events []map[string]any
		if kind == "turn_committed" {
			// fx recognizes this legacy handoff as a replacement when committed.
			h.History[0].Summary = "<context_handoff>\n## Conversation summary\n> earlier\n</context_handoff>"
			for i, turn := range h.History {
				events = append(events, map[string]any{"v": 1, "seq": 5 + i, "turn": 2 + i, "type": kind, "data": turn})
			}
		} else {
			events = []map[string]any{{"v": 1, "seq": 5, "turn": 2, "type": kind, "data": h.History}}
		}
		s := NewEphemeral(t.TempDir())
		requireOK(t, s.RestoreJournal(snapshot, [][]byte{journalRecord(t, events...)}, nil))
		exported, err := s.EngineCheckpoint()
		requireOK(t, err)
		restored, _, err := parseEngineHistory(exported, &checkpointImageResolver{})
		requireOK(t, err)
		if len(restored.History) != len(h.History) || restored.History[0].Summary != h.History[0].Summary || *restored.History[1].User.Text != *h.History[1].User.Text {
			t.Fatalf("%s lost compacted or retained history", kind)
		}
	}
}

// The local fx WASM SDK accepted steering during a lookup and later ran the
// queued follow-up. Restore the journal on either side of follow-up placement.
func TestJournalFollowUpPlacementAfterReopen(t *testing.T) {
	raw, err := os.ReadFile("testdata/journal-queued-inputs.json")
	requireOK(t, err)
	var events []map[string]any
	requireOK(t, json.Unmarshal(raw, &events))
	followID := events[9]["data"].(map[string]any)["id"].(string)
	for _, end := range []int{10, 11, len(events)} {
		root, repo := t.TempDir(), t.TempDir()
		s := newSession(t, root, repo)
		requireOK(t, s.RestoreJournal(nil, [][]byte{journalRecord(t, events[:end]...)}, nil))
		id := s.ID()
		requireOK(t, s.Close())
		reopened, err := OpenID(root, repo, id)
		requireOK(t, err)
		open, pending, last := reopened.ClientTurns()
		switch end {
		case 10:
			if pending || last != "queued-turn" || reopened.NextFollowUp().ID != followID {
				t.Fatalf("before placement: open=%q pending=%t last=%q follow-up=%+v", open, pending, last, reopened.NextFollowUp())
			}
		case 11:
			if !pending || open != followID || reopened.NextFollowUp().ID != "" {
				t.Fatalf("after placement: open=%q pending=%t follow-up=%+v", open, pending, reopened.NextFollowUp())
			}
		default:
			if pending || last != followID || reopened.NextFollowUp().ID != "" {
				t.Fatalf("after commit: pending=%t last=%q follow-up=%+v", pending, last, reopened.NextFollowUp())
			}
		}
		requireOK(t, reopened.Close())
	}
}

func TestJournalSnapshotWritesNamedOpenImagesAndClosedPrefix(t *testing.T) {
	data, err := os.ReadFile("testdata/journal-open-image.fxsn")
	requireOK(t, err)
	pixels, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+jP0cAAAAASUVORK5CYII=")
	requireOK(t, err)
	source := NewEphemeral(t.TempDir())
	read := func(string) ([]byte, error) { return pixels, nil }
	requireOK(t, source.RestoreJournalSnapshot(data, read))
	open, pending, last := source.ClientTurns()
	if !pending {
		t.Fatal("expected a yielded turn")
	}
	seq, turn := binary.LittleEndian.Uint64(data[5:]), binary.LittleEndian.Uint64(data[13:])
	encoded, err := source.JournalSnapshot(seq, turn, last, true, CheckpointMeta{}, "snapshot/model", true)
	requireOK(t, err)
	if len(encoded) == 0 || encoded[4] != 3 {
		t.Fatal("expected a named-image snapshot")
	}
	restored := NewEphemeral(t.TempDir())
	reads := 0
	requireOK(t, restored.RestoreJournalSnapshot(encoded, func(string) ([]byte, error) { reads++; return pixels, nil }))
	id, held, closed := restored.ClientTurns()
	if id != open || held != pending || closed != last || reads != 1 {
		t.Fatalf("open=%q held=%v closed=%q image reads=%d", id, held, closed, reads)
	}
	var count int
	for _, m := range restored.Messages() {
		for _, img := range m.Images {
			if img.Base64 == "" {
				t.Fatal("missing pixels")
			}
			count++
		}
	}
	if count != 2 {
		t.Fatalf("expected both closed and open images, got %d", count)
	}
	requireOK(t, source.QueueFollowUp(FollowUp{ID: "later", Text: "Do the next task"}))
	encoded, err = source.JournalSnapshot(seq, turn, last, true, CheckpointMeta{}, "snapshot/model", true)
	requireOK(t, err)
	if encoded != nil {
		t.Fatal("snapshot covered pending input")
	}
}

func TestJournalSnapshotAfterActiveCompaction(t *testing.T) {
	data, err := os.ReadFile("testdata/journal-open-two.fxsn")
	requireOK(t, err)
	s := NewEphemeral(t.TempDir())
	requireOK(t, s.RestoreJournalSnapshot(data, nil))
	requireOK(t, s.SaveCheckpoint(0, len(s.Messages()), "lookup already finished", CompactionFollowUp{}, ""))
	saved, err := s.JournalSnapshot(12, 2, "closed-one", true, CheckpointMeta{}, "snapshot/model", false)
	requireOK(t, err)
	reopened := NewEphemeral(t.TempDir())
	requireOK(t, reopened.RestoreJournalSnapshot(saved, nil))
	id, pending, last := reopened.ClientTurns()
	if !pending || id != "open-two" || last != "closed-one" || len(reopened.Operations()) != 0 {
		t.Fatalf("open=%q pending=%t last=%q operations=%d", id, pending, last, len(reopened.Operations()))
	}
	for _, msg := range reopened.Messages() {
		if msg.Role == "user" && msg.Content == "Continue snapshot work" {
			return
		}
	}
	t.Fatal("compacted snapshot lost the active prompt")
}

func TestCancelFollowUpPreservesNeighbors(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	s := newSession(t, root, repo)
	for _, id := range []string{"first", "cancel", "last"} {
		requireOK(t, s.QueueFollowUp(FollowUp{ID: id, Text: id}))
	}
	requireOK(t, s.CancelFollowUp("cancel"))
	requireOK(t, s.CancelFollowUp("cancel"))
	id := s.ID()
	requireOK(t, s.Close())
	reopened, err := OpenID(root, repo, id)
	requireOK(t, err)
	defer reopened.Close()
	if reopened.NextFollowUp().ID != "first" || reopened.FollowUpByID("cancel").ID != "" {
		t.Fatal("wrong follow-up after cancellation")
	}
	requireOK(t, reopened.CancelFollowUp("first"))
	if reopened.NextFollowUp().ID != "last" {
		t.Fatal("later follow-up lost")
	}
}
