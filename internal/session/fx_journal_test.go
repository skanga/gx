package session

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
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
		frame(`{"v":1,"seq":5,"ts":5,"kind":"turn_interrupted","turn":1`)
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

func TestFXResumeWaitsForWriterAndRefusesIncompleteTurns(t *testing.T) {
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
	journal := header + frame(2, `"kind":"turn_started","turn":1`)
	log := filepath.Join(dir, "log.jsonl")
	requireOK(t, os.WriteFile(log, []byte(journal), 0600))
	if s, err := open(); !errors.Is(err, errUnfinishedFXTurn) {
		t.Fatalf("open turn: %v, %v", s, err)
	}
	journal = header + frame(2, `"kind":"input_accepted","id":1,"text":"still waiting"`)
	requireOK(t, os.WriteFile(log, []byte(journal), 0600))
	if s, err := open(); err == nil {
		s.Close()
		t.Fatal("imported ahead of queued input")
	}
	if _, err := openSnapshot(profile, repo, id); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unexpected native snapshot: %v", err)
	}
	journal += frame(3, `"kind":"input_withdrawn","id":1`)
	requireOK(t, os.WriteFile(log, []byte(journal), 0600))
	s, err := open()
	requireOK(t, err)
	requireOK(t, s.Close())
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
	})
	requireOK(t, err)
	if len(images) != 2 || images[0].Base64 != encoded || images[1].Base64 != encoded || images[1].ID != 2 {
		t.Fatalf("images: %+v", images)
	}
	requireOK(t, os.WriteFile(filepath.Join(dir, "blobs", digest), []byte("changed"), 0600))
	if _, err := restoreFXImages(dir, []legacyPromptImage{{Path: &name, MediaType: &media, Blob: digest}}); !errors.Is(err, ErrInvalidSessionFormat) {
		t.Fatalf("changed blob: %v", err)
	}
}
