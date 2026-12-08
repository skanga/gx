package session

import (
	"errors"
	"fmt"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInspectFXChildAddress(t *testing.T) {
	root, repo := t.TempDir(), t.TempDir()
	write := func(id, role, header string, records ...string) {
		t.Helper()
		dir := filepath.Join(root, "sessions", "v2", id)
		requireOK(t, os.MkdirAll(dir, 0700))
		var log strings.Builder
		header = fmt.Sprintf(`"kind":"session_created","id":%q,"role":%q,"host":"app","workspace":%q`, id, role, repo) + header
		for i, r := range append([]string{header, `"kind":"set","key":"prefs","value":{"model":"openai/gpt-5","effort":"auto","fast_mode":false}`}, records...) {
			line := fmt.Sprintf(`{"v":1,"seq":%d,"ts":%d,%s`, i+1, i+1, r)
			fmt.Fprintf(&log, "%s,\"crc\":\"%08x\"}\n", line, crc32.Checksum([]byte(line), fxCRC))
		}
		requireOK(t, os.WriteFile(filepath.Join(dir, "log.jsonl"), []byte(log.String()), 0600))
	}
	spawn := func(id, work, name string) string {
		return fmt.Sprintf(`"kind":"child_spawned","child":%q,"work_id":%q,"data":{"agent":%q}`, id, work, name)
	}
	finish := func(id, work string) string {
		return fmt.Sprintf(`"kind":"child_finished","child":%q,"work_id":%q,"outcome":"ok","data":{"closed":true}`, id, work)
	}
	write("familyRoot01", "root", `,"forked_from":{"id":"source","seq":3}`, spawn("copied", "w0", "inherited"), spawn("first", "w1", "reviewer"), spawn("second", "w2", "reviewer"), finish("first", "w1"), finish("second", "stale"), spawn("nameless", "w", "Bad Name"), spawn("helper", "w", "helper"))
	write("first", "child", `,"parent":"familyRoot01"`, spawn("leaf", "w", "worker"))
	write("leaf", "child", `,"parent":"first"`, `"kind":"turn_started","turn":1`, `"kind":"item","turn":1,"type":"user","data":{"text":"review","images":[]}`, `"kind":"item","turn":1,"type":"assistant","data":{"text":"checked nested change"}`, `"kind":"item","turn":1,"type":"turn_end","data":{"files":[]}`, `"kind":"turn_committed","turn":1`)
	const address = "familyRoot01/reviewer/worker"
	detail, err := Inspect(root, repo, address, 1)
	requireOK(t, err)
	if detail.Address != address || detail.ID != "leaf" || len(detail.History) != 1 || detail.History[0].Assistant == nil || *detail.History[0].Assistant != "checked nested change" {
		t.Fatalf("%+v", detail)
	}
	for _, name := range []string{"missing", "inherited"} {
		_, err := Inspect(root, repo, "familyRoot01/"+name, 0)
		var missing *AgentAddressError
		if !errors.As(err, &missing) || missing.Code != "AgentNotFound" || !strings.HasSuffix(missing.Message, "its agents: reviewer, helper") {
			t.Fatalf("%v", err)
		}
	}
	for _, addr := range []string{"first/worker", "leaf"} {
		if _, err := Inspect(root, repo, addr, 0); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("%s: %v", addr, err)
		}
	}
}
