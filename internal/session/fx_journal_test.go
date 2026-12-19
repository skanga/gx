package session

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gx/internal/filelock"
)

func TestFXCatalogJournalAndInterruptedDetail(t *testing.T) {
	base := t.TempDir()
	id := "example"
	dir := filepath.Join(base, id)
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	frame := func(prefix string) string {
		return fmt.Sprintf("%s,\"crc\":\"%08x\"}\n", prefix, crc32.Checksum([]byte(prefix), crc32.MakeTable(crc32.Castagnoli)))
	}
	write := func(path, data string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	index := filepath.Join(base, "index.jsonl")
	log := filepath.Join(dir, "log.jsonl")
	put := frame(`{"op":"put","id":"example","role":"root","host":"ask","workspace":"/repo","created":1,"updated":1,"turns":0,"opened":[0,1,0,0,0]`)
	header := frame(`{"v":1,"seq":1,"ts":1,"kind":"session_created","id":"example","workspace":"/repo","role":"root","host":"ask"`)
	journal := header + frame(`{"v":1,"seq":2,"ts":2,"kind":"set","key":"title","value":"hello"`) +
		frame(`{"v":1,"seq":3,"ts":3,"kind":"turn_started","turn":1`) +
		frame(`{"v":1,"seq":4,"ts":4,"kind":"item","turn":1,"type":"user","data":{"text":"hello","images":[]}`) +
		frame(`{"v":1,"seq":5,"ts":5,"kind":"turn_interrupted","turn":1,"reason":"cancel"`)
	write(log, journal+"partial")
	if _, err := inspectFXJournal(dir, id, 0); !errors.Is(err, ErrInvalidSessionFormat) {
		t.Fatalf("missing preferences: %v", err)
	}
	journal += frame(`{"v":1,"seq":6,"ts":6,"kind":"set","key":"prefs","value":{"model":"fixture","effort":"auto","fast_mode":false}`)
	write(log, journal+"partial")
	entries, err := fxCatalog(base)
	if err != nil || len(entries) != 0 {
		t.Fatalf("missing index: %v %v", entries, err)
	}
	write(index, "bad\n"+put+"partial")
	entries, err = fxCatalog(base)
	if err != nil {
		t.Fatal(err)
	}
	summary, ok := fxCatalogSummary(base, entries[id])
	if !ok || summary.Title != "hello" || summary.Updated != 5 || summary.Turns != 1 {
		t.Fatalf("stale catalog: %+v", summary)
	}
	detail, err := inspectFXJournal(dir, id, 0)
	if err != nil || len(detail.History) != 1 {
		t.Fatalf("detail: %+v %v", detail, err)
	}
	for _, suffix := range []string{"bad\n", "\n", strings.Replace(frame(`"kind":"closed"`), "closed", "broken", 1)} {
		write(log, journal+suffix)
		if _, err := inspectFXJournal(dir, id, 0); !errors.Is(err, ErrInvalidSessionFormat) {
			t.Fatalf("complete corrupt final frame %q: %v", suffix, err)
		}
	}
	write(log, header+"bad\n"+journal)
	if _, err := inspectFXJournal(dir, id, 0); !errors.Is(err, ErrInvalidSessionFormat) {
		t.Fatalf("interior corruption: %v", err)
	}
	write(index, put+frame(`{"op":"del","id":"example","ts":9`)+put)
	entries, err = fxCatalog(base)
	if err != nil || entries[id].Op != "del" {
		t.Fatalf("deleted: %v %v", entries, err)
	}
}

func TestFXResumeWaitsForWriterAndRestoresQueuedInput(t *testing.T) {
	profile, repo := t.TempDir(), t.TempDir()
	const id = "journal12345"
	dir := filepath.Join(profile, "sessions", "v2", id)
	requireOK(t, os.MkdirAll(dir, 0700))
	lock, err := filelock.Try(filepath.Join(dir, "lock"))
	requireOK(t, err)
	open := func() (*Session, error) { return OpenID(profile, repo, dir) }
	if s, err := open(); !errors.Is(err, filelock.ErrBusy) {
		t.Fatalf("writer held: %v, %v", s, err)
	}
	requireOK(t, lock.Close())
	ws, _ := json.Marshal(repo)
	frame := func(seq int, body string) string {
		line := fmt.Sprintf(`{"v":1,"seq":%d,"ts":%d,%s`, seq, seq, body)
		return fmt.Sprintf("%s,\"crc\":\"%08x\"}\n", line, crc32.Checksum([]byte(line), fxCRC))
	}
	header := frame(1, fmt.Sprintf(`"kind":"session_created","role":"root","host":"app","workspace":%s,"id":%q`, ws, id))
	log := filepath.Join(dir, "log.jsonl")
	journal := header + frame(2, `"kind":"input_accepted","id":1,"text":"still waiting"`)
	journal += frame(3, `"kind":"input_accepted","id":2,"text":"already delivered"`) +
		frame(4, `"kind":"input_delivered","id":2`) +
		frame(5, `"kind":"input_accepted","id":3,"text":"withdrawn"`) +
		frame(6, `"kind":"input_withdrawn","id":3`) +
		frame(7, `"kind":"input_accepted","id":4,"text":"and another"`)
	requireOK(t, os.WriteFile(log, []byte(journal), 0600))
	s, err := open()
	requireOK(t, err)
	if s.HasPendingForegroundWork() || s.HasPendingTurn() {
		t.Fatal("import submitted queued prompts")
	}
	// A later editor can accept more input before a terminal claims the draft.
	requireOK(t, s.SaveEditorSteering([]string{"from editor"}, nil))
	requireOK(t, s.Close())
	s, err = open()
	requireOK(t, err)
	draft, err := s.TakeRestoredDraft()
	requireOK(t, err)
	if draft == nil || len(draft.Prompts) != 3 || draft.Prompts[0].Content != "still waiting" || draft.Prompts[1].Content != "and another" || draft.Prompts[2].Content != "from editor" {
		t.Fatalf("draft %+v", draft)
	}
	requireOK(t, s.Close())
	s, err = open()
	requireOK(t, err)
	defer s.Close()
	draft, err = s.TakeRestoredDraft()
	requireOK(t, err)
	if draft != nil {
		t.Fatal("restored twice")
	}
}

func TestFXPromptImageRestoresJournalBytes(t *testing.T) {
	dir := t.TempDir()
	requireOK(t, os.Mkdir(filepath.Join(dir, "blobs"), 0700))
	raw := []byte("GIF89a\x01\x00\x01\x00")
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	requireOK(t, os.WriteFile(filepath.Join(dir, "blobs", digest), raw, 0600))
	encoded := base64.StdEncoding.EncodeToString(raw)
	name, media := "never-on-disk.gif", "image/gif"
	images, err := restoreFXImages(dir, []legacyPromptImage{
		{ID: 1, Path: &name, MediaType: &media, Inline: &encoded, Digest: digest},
		{ID: 2, Path: &name, MediaType: &media, Blob: digest},
		{ID: 3, Path: &name, MediaType: &media, SourceRef: "host:original"},
	})
	requireOK(t, err)
	if len(images) != 3 || images[0].Base64 != encoded || images[1].Base64 != encoded || images[1].ID != 2 ||
		images[2].Base64 != "" || images[2].ID != 3 || images[2].SourceRef != "host:original" {
		t.Fatalf("images: %+v", images)
	}
	requireOK(t, os.WriteFile(filepath.Join(dir, "blobs", digest), []byte("changed"), 0600))
	if _, err := restoreFXImages(dir, []legacyPromptImage{{Path: &name, MediaType: &media, Blob: digest}}); !errors.Is(err, ErrInvalidSessionFormat) {
		t.Fatalf("changed blob: %v", err)
	}
}

func TestFXCrashBoundaries(t *testing.T) {
	const user = `"kind":"item","turn":1,"type":"user","data":{"text":"continue me","images":[]}`
	const assistant = `"kind":"item","turn":1,"type":"assistant","data":{"text":"done"}`
	const end = `"kind":"item","turn":1,"type":"turn_end","data":{"files":[]}`
	const closed = `"kind":"turn_interrupted","turn":1,"reason":"closed"`
	const repaired = `"kind":"turn_interrupted","turn":1,"reason":"crash"`
	var clean [32]byte
	clean[0], clean[1], clean[2] = 1, 1, 1
	binary.LittleEndian.PutUint32(clean[28:], crc32.ChecksumIEEE(clean[:28]))
	recovery := fmt.Sprintf(`"kind":"item","turn":1,"type":"recovery","data":{"record":"%x"}`, clean)
	clean[4]++
	damaged := fmt.Sprintf(`"kind":"item","turn":1,"type":"recovery","data":{"record":"%x"}`, clean)
	for _, tc := range []struct {
		name    string
		items   []string
		pending bool
		crashes uint8
		turns   int
	}{
		{"before prompt", nil, false, 0, 0},
		{"crash before prompt", []string{repaired}, false, 0, 0},
		{"after prompt", []string{user}, true, 1, 0},
		{"already repaired", []string{user, repaired}, true, 1, 0},
		{"host yield", []string{user, `"kind":"item","turn":1,"type":"turn_yielded","data":{}`}, true, 0, 0},
		{"orderly close", []string{user, closed}, true, 0, 0},
		{"clean record", []string{user, recovery}, true, 0, 0},
		{"damaged recovery record", []string{user, damaged}, true, 1, 0},
		{"torn commit", []string{user, assistant, end}, false, 0, 1},
		{"repaired after turn end", []string{user, assistant, end, repaired}, false, 0, 1},
		{"superseding prompt", []string{user, repaired, `"kind":"turn_started","turn":2`, `"kind":"item","turn":2,"type":"user","data":{"text":"new","images":[]}`, `"kind":"item","turn":2,"type":"turn_end","data":{"files":[]}`, `"kind":"turn_committed","turn":2`}, false, 0, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			profile, repo := t.TempDir(), t.TempDir()
			const id = "journal12345"
			dir := filepath.Join(profile, "sessions", "v2", id)
			requireOK(t, os.MkdirAll(dir, 0700))
			requireOK(t, os.WriteFile(filepath.Join(dir, "lock"), nil, 0600))
			ws, _ := json.Marshal(repo)
			items := []string{fmt.Sprintf(`"kind":"session_created","id":%q,"workspace":%s,"role":"root","host":"app"`, id, ws), `"kind":"turn_started","turn":1`}
			var log strings.Builder
			for i, item := range append(items, tc.items...) {
				line := fmt.Sprintf(`{"v":1,"seq":%d,"ts":%d,%s`, i+1, i+1, item)
				fmt.Fprintf(&log, "%s,\"crc\":\"%08x\"}\n", line, crc32.Checksum([]byte(line), fxCRC))
			}
			log.WriteString(`{"v":1`)
			requireOK(t, os.WriteFile(filepath.Join(dir, "log.jsonl"), []byte(log.String()), 0600))
			put := fmt.Sprintf(`{"op":"put","id":%q,"role":"root","host":"app","workspace":%s,"created":1,"updated":1,"turns":0,"opened":[1,0,0,0,0]`, id, ws)
			frame := fmt.Sprintf("%s,\"crc\":\"%08x\"}\n", put, crc32.Checksum([]byte(put), fxCRC))
			requireOK(t, os.WriteFile(filepath.Join(filepath.Dir(dir), "index.jsonl"), []byte(frame), 0600))
			// The hint follows the journal's last turn boundary. Repair and
			// resume can still find an empty prompt or a torn commit inside it.
			if got := HasInterruptedTurn(profile, repo); got != (tc.name != "superseding prompt") {
				t.Fatalf("unexpected startup hint: %v", got)
			}
			s, err := OpenID(profile, repo, id)
			requireOK(t, err)
			defer s.Close()
			if s.HasPendingTurn() != tc.pending || len(s.state.TurnSeals) != tc.turns {
				t.Fatalf("pending %v, seals %d", s.HasPendingTurn(), len(s.state.TurnSeals))
			}
			if tc.pending {
				wantNotice := tc.name != "host yield"
				if s.StoppedBeforeFinish() != wantNotice {
					t.Fatalf("expected stopped-turn warning: %v", wantNotice)
				}
				_, stopped, err := s.ClaimPendingTurn(PendingTurnClaim{Interactive: true})
				requireOK(t, err)
				messages := s.Messages()
				if (messages[len(messages)-1].Content == resumeNotice) != wantNotice {
					t.Fatalf("unexpected resume context: %+v", messages)
				}
				if stopped || s.state.TurnCrashes != tc.crashes {
					t.Fatalf("stopped %v, crashes %d", stopped, s.state.TurnCrashes)
				}
			}
		})
	}
}

func TestFXQueuedPromptBlobAndSnapshots(t *testing.T) {
	dir, err := filepath.EvalSymlinks(t.TempDir())
	requireOK(t, err)
	requireOK(t, os.Mkdir(filepath.Join(dir, "blobs"), 0700))
	raw := []byte(strings.Repeat("queued input ", 5000))
	digest := fmt.Sprintf("%x", sha256.Sum256(raw))
	requireOK(t, os.WriteFile(filepath.Join(dir, "blobs", digest), raw, 0600))
	image := []byte("GIF89a")
	photo := filepath.Join(dir, "snap.bin")
	requireOK(t, os.WriteFile(photo, image, 0600))
	missing := filepath.Join(dir, "lost.bin")
	name, media := "photo.gif", "image/gif"
	good := legacyPromptImage{ID: 9, Path: &name, MediaType: &media, Snapshot: &photo, Digest: fmt.Sprintf("%x", sha256.Sum256(image))}
	bad := good
	bad.Snapshot = &missing
	corrupt := good
	corrupt.Digest = digest
	ref := fmt.Sprintf(`{"$blob":"%s"}`, digest)
	lost := strings.Repeat("a", 64)
	inputs := []fxRecord{
		{ID: json.RawMessage("1"), Text: ref, Blobs: []string{digest}, Images: []legacyPromptImage{good, bad, corrupt}},
		{ID: json.RawMessage("2"), Text: fmt.Sprintf(`{"$blob":"%s"}`, lost), Blobs: []string{lost}},
		{ID: json.RawMessage("3"), Text: ref},
	}
	draft, err := restoreFXInputs(dir, inputs, nil)
	requireOK(t, err)
	if draft.Unreadable != 1 || draft.MissingImages != 2 || len(draft.Prompts) != 2 || draft.Prompts[0].Content != string(raw) || draft.Prompts[1].Content != ref || len(draft.Prompts[0].Images) != 1 || draft.Prompts[0].Images[0].ID != 9 {
		t.Fatalf("unreadable %d, missing images %d, prompts %d", draft.Unreadable, draft.MissingImages, len(draft.Prompts))
	}
}

func TestFXResumeExplicitlyInterruptedCall(t *testing.T) {
	profile, repo := t.TempDir(), t.TempDir()
	const id = "interrupt123"
	dir := filepath.Join(profile, "sessions", "v2", id)
	requireOK(t, os.MkdirAll(dir, 0700))
	requireOK(t, os.WriteFile(filepath.Join(dir, "lock"), nil, 0600))
	// The content-addressed blob contains one stdout frame captured before cancellation.
	frame := append([]byte("FXRPLY01"), 0)
	frame = binary.LittleEndian.AppendUint64(frame, uint64(len("saved\n")))
	frame = append(frame, "saved\n"...)
	digest := fmt.Sprintf("%x", sha256.Sum256(frame))
	handle := "fx-command-replay-" + digest + ".bin"
	requireOK(t, os.Mkdir(filepath.Join(dir, "blobs"), 0700))
	requireOK(t, os.WriteFile(filepath.Join(dir, "blobs", digest), frame, 0600))
	var journal strings.Builder
	for i, record := range []string{
		fmt.Sprintf(`"kind":"session_created","id":%q,"workspace":%q,"role":"root","host":"app"`, id, repo),
		`"kind":"turn_started","turn":1`,
		`"kind":"item","turn":1,"type":"user","data":{"text":"update the file","images":[]}`,
		`"kind":"item","turn":1,"type":"assistant","data":{"text":"old pending text"}`,
		`"kind":"item","turn":1,"type":"tool_call","data":{"call_id":"active","tool_name":"run_command","arguments_json":"{\"command\":\"slow\"}"}`,
		fmt.Sprintf(`"kind":"item","turn":1,"type":"interruption","data":{"partial_text":"stopping","reason":"cancelled","cancellation_origin":"compaction","files":[],"command_replay_ref":%q,"command_replay_bytes":%d}`, handle, len(frame)),
		`"kind":"turn_interrupted","turn":1,"reason":"cancel"`,
	} {
		line := fmt.Sprintf(`{"v":1,"seq":%d,"ts":%d,%s`, i+1, i+1, record)
		fmt.Fprintf(&journal, "%s,\"crc\":\"%08x\"}\n", line, crc32.Checksum([]byte(line), fxCRC))
	}
	requireOK(t, os.WriteFile(filepath.Join(dir, "log.jsonl"), []byte(journal.String()), 0600))
	for range 2 {
		s, err := OpenID(profile, repo, dir)
		requireOK(t, err)
		messages := s.Messages()
		if last := messages[len(messages)-1]; last.TurnSummary == nil || last.TurnSummary.CancellationOrigin != "compaction" {
			t.Fatal("resume lost the cancellation origin")
		}
		detail, err := Inspect(profile, repo, id, 0)
		requireOK(t, err)
		if len(detail.History) != 1 || detail.History[0].CancellationOrigin != "" {
			t.Fatal(detail)
		}
		h := s.ContextMessages()
		if len(h) != 4 || h[3].Content != fxAbortedTurnContext || h[1].Content != "stopping" || len(h[1].Calls) != 1 || h[1].Calls[0].ID != "active" || h[2].ToolCallID != "active" || !strings.Contains(h[2].Content, "<command_output_handle>"+handle+"</command_output_handle>") || !h[2].ToolFailed || s.HasPendingTurn() {
			t.Fatalf("resume history %+v", h)
		}
		f, err := s.OpenShellReplay(handle)
		requireOK(t, err)
		data, err := io.ReadAll(f)
		requireOK(t, err)
		requireOK(t, f.Close())
		if string(data) != "saved\n" {
			t.Fatalf("captured command output %q", data)
		}
		if !recoveryLedger(&s.state) {
			t.Fatal("imported ledger cannot recover this turn")
		}
		requireOK(t, s.Close())
		d, err := Inspect(profile, repo, id, 0)
		requireOK(t, err)
		if len(d.History) != 1 || d.History[0].Kind != "interrupted" || d.History[0].Call == nil || d.History[0].Call.Arguments != `{"command":"slow"}` || d.History[0].Execution != nil || d.History[0].Assistant == nil || *d.History[0].Assistant != "stopping" {
			t.Fatalf("inspected history %+v", d.History)
		}
	}
}

func TestFXFutureJournalRecords(t *testing.T) {
	const id = "FutureRecords"
	profile, repo := t.TempDir(), t.TempDir()
	fxFamilyFixture(t, profile, repo)(id, "root", "",
		`"kind":"future_event","turn":{},"blobs":false`,
		`"kind":"item","type":"future_item","turn":1,"data":null`,
		`"kind":"turn_started","turn":1,"images":false`,
		`"kind":"item","type":"user","turn":1,"data":{"text":"original prompt","images":[]}`,
		`"kind":"item","type":"future_item","turn":2,"data":{"$blob":"unknown-format"}`,
		`"kind":"turn_interrupted","turn":1,"reason":"failed"`,
		`"kind":"item","type":"future_item","turn":1,"data":{}`,
		`"kind":"input_accepted","id":2,"text":"later prompt","turn":{}`)
	dir := filepath.Join(profile, "sessions", "v2", id)
	detail, err := inspectFXJournal(dir, id, 0)
	requireOK(t, err)
	if len(detail.History) != 1 || detail.History[0].User.Text != "original prompt" || detail.History[0].Kind != "interrupted" {
		t.Fatal(detail)
	}
	s, err := OpenID(profile, repo, id)
	requireOK(t, err)
	defer s.Close()
	messages, _, notices := s.EditorTranscript()
	if len(messages) == 0 || len(notices) != 1 || notices[len(messages)-1] != "Failed" {
		t.Fatalf("replayed %d messages with notices %v", len(messages), notices)
	}
	draft, err := s.TakeRestoredDraft()
	requireOK(t, err)
	if draft == nil || len(draft.Prompts) != 1 || draft.Prompts[0].Content != "later prompt" {
		t.Fatal(draft)
	}
}
