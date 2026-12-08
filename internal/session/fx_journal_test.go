package session

import (
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"testing"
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
