package session

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"os"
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
